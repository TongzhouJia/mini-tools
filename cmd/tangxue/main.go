// tangxue: 手机 App「躺着学」的电脑端——存题、存每课的语法、记答案。
package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const help = `tangxue —— 手机 App「躺着学」的电脑端（默认 :8096，局域网能连）

干什么：
  手机上一句一句做翻译题：上面是中文，下面自己写日语（或英语），交了跟答案逐字对比、
  标出哪儿不一样（判不判自己选）。左上角目录里一课一课的，能导入、能删；每课的语法自己粘。
  这个服务给 App 存题、存语法、记答案。页面在 App 里头，电脑关着也能接着做存在手机上的题，
  只是导入、删课、存语法要等电脑开着。

题放哪：
  -dir 目录（默认 ~/Documents/我太想进步了🥺/躺着学）里的 .md / .csv / .txt，连子目录；
  . 或 _ 开头的文件和目录不算。格式见那个目录里的 _格式说明.md（App 的导入页也有，能一键复制给出题的 AI）。
  App 里导入的题也写进这个目录，一课一个文件；App 里删课＝把那课挪进回收站（一个文件好几课的，只挪走那一课）。
  目录里课的顺序＝文件修改时间从早到晚，新导入的在最后。
答题记录、错题记录与笔记记录：
  题目目录下的「答题记录/日期.csv」全量不变，交一句记一行：时间、课、题号、中文、你写的、答案、对不对、判不判、笔记。
  题目目录下的「错题记录/日期.csv」只记每课做完结算时经你筛选后（没被你点「算对」放回）真正算错的题（含笔记）。
  题目目录下的「笔记记录/日期.csv」按题汇总当天记下的疑问或笔记：时间、课、题号、笔记、中文、你写的、答案。
  这三个子目录都不算题。
小抄、语音存哪：
  -data 目录（默认 ~/.local/share/tangxue）：grammar.json 是 App 里手动改过或接口传进来的小抄，
  audio/ 是念日语的 mp3（一句一个，按字算哈希），state.json 是手机上正在做哪课。
  题目文件里「答案」底下写「小抄」一段，导入时也会直接认成这课的小抄。
念日语：
  App 每次刷新把所有答案句子报上来，没合成过的排队，后台一句一句交给本机的语音合成（tts，:8089，
  默认声音 m:key-ja＝照谷歌 Achernar 克隆的日语）合成、转 mp3 存下；App 交完一句就放，点喇叭也是它。
  显卡第一次装模型要十几秒，之后一句一秒左右。tts 没开就合不了，App 会退回手机自带的语音（华为没有）。
按钮页（常用操作 :8094）：「躺着学」组——导入剪贴板里的题（连小抄一块导）、复制出题格式。

用法：
  tangxue               起服务（平时归 systemd 用户单元 tangxue.service 管，开机自起）
  tangxue -page FILE    / 上给的网页（默认 ~/android/tangxue/assets/index.html，跟 App 里那份是同一个文件；
                        电脑浏览器开 http://localhost:8096/ 也能做题、导入）
`

var (
	port     = flag.Int("port", 8096, "端口")
	setsDir  = flag.String("dir", "~/Documents/我太想进步了🥺/躺着学", "题目文件目录")
	dataDir  = flag.String("data", "~/.local/share/tangxue", "语法、答案存这儿")
	pagePath = flag.String("page", "~/android/tangxue/assets/index.html", "/ 上给的网页")
	ttsURL   = flag.String("tts", "http://127.0.0.1:8089", "本机语音合成（tts）的地址")
	ttsVoice = flag.String("voice", "m:key-ja", "念日语用的声音（tts 里的 id）")
)

func expand(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

type server struct {
	sets, data, page string
	mu               sync.Mutex // answers.jsonl、grammar.json、题目文件的改写

	// 语音：排队等合成的句子。busy 保证同一时间只合一句（后台队列和点喇叭现合的共用显卡）。
	qmu     sync.Mutex
	pending []string
	inq     map[string]bool
	wake    chan struct{}
	busy    sync.Mutex
}

func main() {
	flag.Usage = func() { fmt.Fprint(os.Stderr, help, "\n开关：\n"); flag.PrintDefaults() }
	for _, a := range os.Args[1:] {
		if a == "help" {
			flag.Usage()
			return
		}
	}
	flag.Parse()

	s := &server{sets: expand(*setsDir), data: expand(*dataDir), page: expand(*pagePath),
		inq: map[string]bool{}, wake: make(chan struct{}, 1)}
	if err := os.MkdirAll(filepath.Join(s.data, "audio"), 0o755); err != nil {
		log.Fatalf("建不了数据目录：%v", err)
	}
	if err := os.MkdirAll(s.sets, 0o755); err != nil {
		log.Printf("题目目录建不了：%v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/sets", s.handleSets)
	mux.HandleFunc("/api/import", s.handleImport)
	mux.HandleFunc("/api/delete", s.handleDelete)
	mux.HandleFunc("/api/grammar", s.handleGrammar)
	mux.HandleFunc("/api/note", s.handleNote)
	mux.HandleFunc("/api/answer", s.handleAnswer)
	mux.HandleFunc("/api/wrong", s.handleWrong)
	mux.HandleFunc("/api/tts", s.handleTTS)
	mux.HandleFunc("/api/tts/batch", s.handleTTSBatch)
	mux.HandleFunc("/api/state", s.handleState)
	go s.ttsWorker()
	mux.HandleFunc("/api/ping", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]any{"ok": true}) })
	mux.HandleFunc("/", s.handlePage)
	addr := fmt.Sprintf("0.0.0.0:%d", *port)
	log.Printf("躺着学 在 %s，题目 %s，数据 %s", addr, s.sets, s.data)
	log.Fatal(http.ListenAndServe(addr, logged(mux)))
}

// ---------- 题 ----------

type fileOut struct {
	File  string `json:"file"`
	Mtime int64  `json:"mtime"`
	Text  string `json:"text"`
}

// 答题记录、筛选后的错题记录和笔记记录放在题目目录底下这三个子目录里，扫题的时候跳过。
const (
	logDirName   = "答题记录"
	wrongDirName = "错题记录"
	noteDirName  = "笔记记录"
)

func lessonFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".md", ".csv", ".txt":
		return true
	}
	return false
}

func (s *server) readSets() []fileOut {
	out := []fileOut{}
	filepath.WalkDir(s.sets, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if p != s.sets && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || (d.IsDir() && (name == logDirName || name == wrongDirName || name == noteDirName))) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !lessonFile(name) {
			return nil
		}
		info, err := os.Stat(p)
		if err != nil || info.Size() > 2<<20 {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(s.sets, p)
		out = append(out, fileOut{filepath.ToSlash(rel), info.ModTime().UnixMilli(), string(b)})
		return nil
	})
	// 早的在前：像课本一样一课一课往下，新导入的排最后。
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Mtime != out[j].Mtime {
			return out[i].Mtime < out[j].Mtime
		}
		return out[i].File < out[j].File
	})
	return out
}

func (s *server) handleSets(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	g := s.loadGrammar()
	notes := s.loadNotes()
	s.mu.Unlock()
	s.qmu.Lock()
	n := len(s.pending)
	s.qmu.Unlock()
	writeJSON(w, map[string]any{"sets": s.readSets(), "grammar": g, "notes": notes, "ttsPending": n})
}

// 客户端给的相对路径 → 题目目录里的绝对路径；出了目录就不认。
func (s *server) resolve(rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return "", errors.New("文件名不对")
	}
	p := filepath.Join(s.sets, filepath.FromSlash(rel))
	r, err := filepath.Rel(s.sets, p)
	if err != nil || r == "." || strings.HasPrefix(r, "..") {
		return "", errors.New("文件名不对")
	}
	return p, nil
}

// ---------- 导入：一课一个文件 ----------

type importReq struct {
	Lessons []struct {
		Title   string `json:"title"`
		Text    string `json:"text"`
		Grammar string `json:"grammar"`
		Cheat   string `json:"cheat"`
	} `json:"lessons"`
}

func safeName(t string) string {
	t = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.ReplaceAll(t, "**", ""))
	t = strings.TrimLeft(strings.TrimSpace(t), "._ ")
	rs := []rune(t)
	if len(rs) > 40 {
		rs = rs[:40]
	}
	if len(rs) == 0 {
		return "课"
	}
	return string(rs)
}

func (s *server) handleImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var q importReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&q); err != nil || len(q.Lessons) == 0 {
		writeErr(w, "没收到题")
		return
	}
	if len(q.Lessons) > 200 {
		writeErr(w, "一次导入太多了（最多 200 课）")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	stamp := now.Format("20060102-150405")
	files := []string{}
	keys := []string{}
	var gMap map[string]string
	gDirty := false
	for i, l := range q.Lessons {
		text := strings.TrimSpace(strings.ReplaceAll(l.Text, "\r\n", "\n"))
		if text == "" {
			continue
		}
		headTitle := strings.TrimSpace(l.Title)
		firstLine := strings.SplitN(text, "\n", 2)[0]
		if strings.HasPrefix(firstLine, "##") {
			headTitle = strings.TrimSpace(strings.TrimLeft(firstLine, "#"))
		} else if headTitle != "" && !strings.HasPrefix(firstLine, "#") {
			text = "## " + headTitle + "\n" + text
		}
		if headTitle == "" {
			headTitle = "课"
		}
		name := fmt.Sprintf("%s_%02d_%s.md", stamp, i+1, safeName(headTitle))
		p := filepath.Join(s.sets, name)
		for n := 2; ; n++ {
			if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
				break
			}
			name = fmt.Sprintf("%s_%02d_%s_%d.md", stamp, i+1, safeName(headTitle), n)
			p = filepath.Join(s.sets, name)
		}
		if err := os.WriteFile(p, []byte(text+"\n"), 0o644); err != nil {
			writeErr(w, "写文件失败："+err.Error())
			return
		}
		// 修改时间一课比一课晚一毫秒，目录里的顺序就是粘进来的顺序。
		t := now.Add(time.Duration(i) * time.Millisecond)
		os.Chtimes(p, t, t)
		key := name + "#" + headTitle
		gram := strings.TrimSpace(strings.ReplaceAll(l.Grammar, "\r\n", "\n"))
		if gram == "" {
			gram = strings.TrimSpace(strings.ReplaceAll(l.Cheat, "\r\n", "\n"))
		}
		if gram != "" {
			if gMap == nil {
				gMap = s.loadGrammar()
			}
			gMap[key] = gram
			gDirty = true
		}
		files = append(files, name)
		keys = append(keys, key)
	}
	if gDirty {
		if err := s.saveGrammar(gMap); err != nil {
			writeErr(w, "存小抄失败："+err.Error())
			return
		}
	}
	log.Printf("导入 %d 课：%s", len(files), strings.Join(files, "、"))
	writeJSON(w, map[string]any{"ok": true, "files": files, "keys": keys})
}

// ---------- 删课：挪进回收站 ----------

type deleteReq struct {
	File  string `json:"file"`
	Mtime int64  `json:"mtime"`
	Start int    `json:"start"` // 这一课在文件里的行号范围 [start, end)，App 解析时记的
	End   int    `json:"end"`
	Whole bool   `json:"whole"` // 文件里就这一课：整个文件进回收站
	Title string `json:"title"`
	Key   string `json:"key"`
}

func trash(p string) error {
	out, err := exec.Command("gio", "trash", p).CombinedOutput()
	if err != nil {
		return fmt.Errorf("挪进回收站失败：%v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (s *server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var q deleteReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&q); err != nil {
		writeErr(w, "看不懂")
		return
	}
	p, err := s.resolve(q.File)
	if err != nil {
		writeErr(w, err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := os.Stat(p)
	if err != nil {
		writeErr(w, "电脑上已经没有这个文件了，刷新一下")
		return
	}
	if q.Mtime != 0 && info.ModTime().UnixMilli() != q.Mtime {
		writeErr(w, "这个文件刚在电脑上改过，刷新一下再删")
		return
	}
	if q.Whole {
		if err := trash(p); err != nil {
			writeErr(w, err.Error())
			return
		}
	} else {
		b, err := os.ReadFile(p)
		if err != nil {
			writeErr(w, err.Error())
			return
		}
		lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(string(b), "\r\n", "\n"), "\r", "\n"), "\n")
		if q.Start < 0 || q.End > len(lines) || q.Start >= q.End {
			writeErr(w, "这课在文件里的位置对不上，刷新一下再删")
			return
		}
		// 删掉的那一课单独存一份扔进回收站，想要回来能从回收站拿。
		cut := strings.Join(lines[q.Start:q.End], "\n")
		tmpDir, err := os.MkdirTemp(s.data, "del-") // 不能放 /tmp：GNOME 的回收站不收内存盘上的文件
		if err != nil {
			writeErr(w, err.Error())
			return
		}
		defer os.RemoveAll(tmpDir)
		stem := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		tp := filepath.Join(tmpDir, fmt.Sprintf("%s（删掉的一课：%s）.md", stem, safeName(q.Title)))
		if err := os.WriteFile(tp, []byte(cut+"\n"), 0o644); err != nil {
			writeErr(w, err.Error())
			return
		}
		if err := trash(tp); err != nil {
			writeErr(w, err.Error())
			return
		}
		rest := append(append([]string{}, lines[:q.Start]...), lines[q.End:]...)
		tmp := filepath.Join(filepath.Dir(p), "."+filepath.Base(p)+".tmp")
		if err := os.WriteFile(tmp, []byte(strings.Join(rest, "\n")), info.Mode().Perm()); err != nil {
			writeErr(w, err.Error())
			return
		}
		if err := os.Rename(tmp, p); err != nil {
			os.Remove(tmp)
			writeErr(w, err.Error())
			return
		}
		os.Chtimes(p, time.Now(), info.ModTime()) // 时间不变，目录里的顺序就不动
	}
	if q.Key != "" {
		g := s.loadGrammar()
		if _, ok := g[q.Key]; ok {
			delete(g, q.Key)
			s.saveGrammar(g)
		}
		notes := s.loadNotes()
		pfx := q.Key + "#"
		nDirty := false
		for k := range notes {
			if strings.HasPrefix(k, pfx) {
				delete(notes, k)
				nDirty = true
			}
		}
		if nDirty {
			s.saveNotes(notes)
		}
	}
	log.Printf("删课：%s「%s」 整个文件=%v", q.File, q.Title, q.Whole)
	writeJSON(w, map[string]any{"ok": true})
}

// ---------- 每课的语法 ----------

func (s *server) loadGrammar() map[string]string {
	g := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(s.data, "grammar.json")); err == nil {
		json.Unmarshal(b, &g)
	}
	return g
}

func (s *server) saveGrammar(g map[string]string) error {
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(s.data, "grammar.json")
	if err := os.WriteFile(p+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

func (s *server) handleGrammar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var q struct {
		Key  string `json:"key"`
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&q); err != nil || q.Key == "" {
		writeErr(w, "看不懂")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.loadGrammar()
	// 留空串在 grammar.json 里（别 delete），这样题目文件里自带了小抄的课也能在 App 里清空；删课时才 delete。
	g[q.Key] = strings.TrimSpace(q.Text)
	if err := s.saveGrammar(g); err != nil {
		writeErr(w, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// ---------- 每题的笔记 ----------

func (s *server) loadNotes() map[string]string {
	m := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(s.data, "notes.json")); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

func (s *server) saveNotes(m map[string]string) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(s.data, "notes.json")
	if err := os.WriteFile(p+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

var noteHeader = []string{"时间", "课", "题号", "笔记", "中文", "你写的", "答案"}

type noteRow struct {
	Date   string `json:"date"`
	Key    string `json:"key"`
	Time   string `json:"time"`
	Lesson string `json:"lesson"`
	No     string `json:"no"`
	Note   string `json:"note"`
	Zh     string `json:"zh"`
	Mine   string `json:"mine"`
	Ref    string `json:"ref"`
}

func (s *server) handleNote(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var q struct {
		Key    string `json:"key"`
		Lesson string `json:"lesson"`
		No     any    `json:"no"`
		Zh     string `json:"zh"`
		Mine   string `json:"mine"`
		Ref    string `json:"ref"`
		Note   string `json:"note"`
		TS     string `json:"ts"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&q); err != nil || q.Key == "" {
		writeErr(w, "看不懂")
		return
	}
	noStr := strings.TrimSpace(fmt.Sprint(q.No))
	if noStr == "" || noStr == "<nil>" {
		writeErr(w, "缺题号")
		return
	}
	nKey := q.Key + "#" + noStr
	note := strings.TrimSpace(strings.ReplaceAll(q.Note, "\r\n", "\n"))
	t := time.Now()
	if q.TS != "" {
		if p, err := time.Parse(time.RFC3339Nano, q.TS); err == nil {
			t = p.Local()
		}
	}
	date := t.Format("2006-01-02")
	timeStr := t.Format("2006-01-02 15:04:05")

	s.mu.Lock()
	defer s.mu.Unlock()

	notes := s.loadNotes()
	if note == "" {
		delete(notes, nKey)
	} else {
		notes[nKey] = note
	}
	if err := s.saveNotes(notes); err != nil {
		writeErr(w, err.Error())
		return
	}

	idxPath := filepath.Join(s.data, "note_rows.json")
	all := []noteRow{}
	if b, err := os.ReadFile(idxPath); err == nil {
		json.Unmarshal(b, &all)
	}
	cutoff := t.AddDate(0, 0, -30).Format("2006-01-02")
	kept := make([]noteRow, 0, len(all)+1)
	replaced := false
	for _, rw := range all {
		if rw.Date < cutoff && rw.Date != date {
			continue
		}
		if rw.Date == date && rw.Key == nKey {
			if note != "" {
				kept = append(kept, noteRow{
					Date:   date,
					Key:    nKey,
					Time:   timeStr,
					Lesson: strings.TrimSpace(q.Lesson),
					No:     noStr,
					Note:   note,
					Zh:     strings.TrimSpace(q.Zh),
					Mine:   strings.TrimSpace(q.Mine),
					Ref:    strings.TrimSpace(q.Ref),
				})
			}
			replaced = true
			continue
		}
		kept = append(kept, rw)
	}
	if !replaced && note != "" {
		kept = append(kept, noteRow{
			Date:   date,
			Key:    nKey,
			Time:   timeStr,
			Lesson: strings.TrimSpace(q.Lesson),
			No:     noStr,
			Note:   note,
			Zh:     strings.TrimSpace(q.Zh),
			Mine:   strings.TrimSpace(q.Mine),
			Ref:    strings.TrimSpace(q.Ref),
		})
	}
	if jb, err := json.Marshal(kept); err == nil {
		if os.WriteFile(idxPath+".tmp", jb, 0o644) == nil {
			os.Rename(idxPath+".tmp", idxPath)
		}
	}

	dayRows := []noteRow{}
	for _, rw := range kept {
		if rw.Date == date {
			dayRows = append(dayRows, rw)
		}
	}
	dir := filepath.Join(s.sets, noteDirName)
	csvPath := filepath.Join(dir, date+".csv")
	if len(dayRows) == 0 {
		os.Remove(csvPath)
		writeJSON(w, map[string]any{"ok": true, "saved": 0})
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, err.Error())
		return
	}
	var buf bytes.Buffer
	buf.WriteString("\ufeff")
	cw := csv.NewWriter(&buf)
	cw.Write(noteHeader)
	for _, rw := range dayRows {
		cw.Write([]string{rw.Time, rw.Lesson, rw.No, rw.Note, rw.Zh, rw.Mine, rw.Ref})
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		writeErr(w, err.Error())
		return
	}
	if err := os.WriteFile(csvPath+".tmp", buf.Bytes(), 0o644); err != nil {
		writeErr(w, err.Error())
		return
	}
	if err := os.Rename(csvPath+".tmp", csvPath); err != nil {
		writeErr(w, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "saved": 1})
}

// ---------- 答案 ----------

func (s *server) handleAnswer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var m map[string]any
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&m); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if t, _ := m["type"].(string); t != "" && t != "answer" { // 1.0 那版判题的回执之类，不记
		writeJSON(w, map[string]any{"ok": true})
		return
	}
	if err := s.logAnswer(m); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

var logHeader = []string{"时间", "课", "题号", "中文", "你写的", "答案", "对不对", "判不判", "笔记"}

// 旧文件如果只有 8 列，顺手补上第 9 列「笔记」，保证同一个 csv 每行列数一致。
func ensureLogCols(p string) {
	b, err := os.ReadFile(p)
	if err != nil || len(b) == 0 {
		return
	}
	raw := strings.TrimPrefix(string(b), "\ufeff")
	recs, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil || len(recs) == 0 || len(recs[0]) >= len(logHeader) {
		return
	}
	var buf bytes.Buffer
	buf.WriteString("\ufeff")
	cw := csv.NewWriter(&buf)
	for i, r := range recs {
		for len(r) < len(logHeader) {
			if i == 0 && len(r) == len(logHeader)-1 {
				r = append(r, "笔记")
			} else {
				r = append(r, "")
			}
		}
		cw.Write(r)
	}
	cw.Flush()
	if cw.Error() == nil && os.WriteFile(p+".tmp", buf.Bytes(), 0o644) == nil {
		os.Rename(p+".tmp", p)
	}
}

// 交一句记一行，按手机上交的那天分文件：答题记录/2026-12-07.csv（带 BOM，表格软件直接认中文）。
func (s *server) logAnswer(m map[string]any) error {
	str := func(k string) string {
		if v, ok := m[k]; ok && v != nil {
			return strings.TrimSpace(fmt.Sprint(v))
		}
		return ""
	}
	t := time.Now()
	if ts := str("ts"); ts != "" {
		if p, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			t = p.Local()
		}
	}
	lesson := str("lesson")
	if lesson == "" {
		lesson = str("group") // 1.0 那版叫 group
	}
	mine := str("mine")
	verdict := ""
	switch {
	case mine == "":
		verdict = "没写"
	case m["same"] == true:
		verdict = "全对"
	case m["same"] == false:
		verdict = "有出入"
		if n, ok := m["diffs"].(float64); ok && n > 0 {
			verdict = fmt.Sprintf("有出入 %d 处", int(n))
		}
	}
	mode := map[string]string{"judge": "判", "free": "不判"}[str("mode")]
	dir := filepath.Join(s.sets, logDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	p := filepath.Join(dir, t.Format("2006-01-02")+".csv")
	s.mu.Lock()
	defer s.mu.Unlock()
	_, statErr := os.Stat(p)
	if statErr == nil {
		ensureLogCols(p)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	if errors.Is(statErr, fs.ErrNotExist) {
		f.WriteString("\ufeff")
		w.Write(logHeader)
	}
	w.Write([]string{t.Format("2006-01-02 15:04:05"), lesson, str("no"), str("zh"), mine, str("ref"), verdict, mode, str("note")})
	w.Flush()
	return w.Error()
}

// ---------- 筛选后的错题记录：只记结算页经他筛选后仍留在错题里的题 ----------

var wrongHeader = []string{"时间", "课", "题号", "中文", "你写的", "答案", "对不对", "笔记"}

type wrongItemReq struct {
	No    any    `json:"no"`
	Zh    string `json:"zh"`
	Mine  string `json:"mine"`
	Ref   string `json:"ref"`
	Diffs int    `json:"diffs"`
	Note  string `json:"note"`
}

type wrongReq struct {
	RunID  string         `json:"runId"`
	TS     string         `json:"ts"`
	Lesson string         `json:"lesson"`
	Items  []wrongItemReq `json:"items"`
}

type wrongRow struct {
	Time    string `json:"time"`
	Lesson  string `json:"lesson"`
	No      string `json:"no"`
	Zh      string `json:"zh"`
	Mine    string `json:"mine"`
	Ref     string `json:"ref"`
	Verdict string `json:"verdict"`
	Note    string `json:"note"`
}

type wrongBatch struct {
	RunID string     `json:"runId"`
	Date  string     `json:"date"`
	Rows  []wrongRow `json:"rows"`
}

func (s *server) handleWrong(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var q wrongReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&q); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	t := time.Now()
	if q.TS != "" {
		if p, err := time.Parse(time.RFC3339Nano, q.TS); err == nil {
			t = p.Local()
		}
	}
	date := t.Format("2006-01-02")
	timeStr := t.Format("2006-01-02 15:04:05")
	lesson := strings.TrimSpace(q.Lesson)
	runID := strings.TrimSpace(q.RunID)
	if runID == "" {
		runID = date + ":" + lesson
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	idxPath := filepath.Join(s.data, "wrong_batches.json")
	batches := []wrongBatch{}
	if b, err := os.ReadFile(idxPath); err == nil {
		json.Unmarshal(b, &batches)
	}
	cutoff := t.AddDate(0, 0, -30).Format("2006-01-02")
	kept := make([]wrongBatch, 0, len(batches)+1)
	prevTimes := map[string]string{}
	foundIdx := -1
	for _, b := range batches {
		if b.Date < cutoff && b.Date != date {
			continue
		}
		if b.Date == date && b.RunID == runID {
			for _, rw := range b.Rows {
				prevTimes[rw.No] = rw.Time
			}
			foundIdx = len(kept)
		}
		kept = append(kept, b)
	}

	rows := make([]wrongRow, 0, len(q.Items))
	for _, it := range q.Items {
		noStr := strings.TrimSpace(fmt.Sprint(it.No))
		mine := strings.TrimSpace(it.Mine)
		verdict := "有出入"
		if mine == "" {
			verdict = "没写"
		} else if it.Diffs > 0 {
			verdict = fmt.Sprintf("有出入 %d 处", it.Diffs)
		}
		rowTime := timeStr
		if pt := prevTimes[noStr]; pt != "" {
			rowTime = pt
		}
		rows = append(rows, wrongRow{
			Time:    rowTime,
			Lesson:  lesson,
			No:      noStr,
			Zh:      strings.TrimSpace(it.Zh),
			Mine:    mine,
			Ref:     strings.TrimSpace(it.Ref),
			Verdict: verdict,
			Note:    strings.TrimSpace(it.Note),
		})
	}
	if foundIdx >= 0 {
		kept[foundIdx].Rows = rows
	} else if len(rows) > 0 {
		kept = append(kept, wrongBatch{RunID: runID, Date: date, Rows: rows})
	}
	if jb, err := json.Marshal(kept); err == nil {
		if os.WriteFile(idxPath+".tmp", jb, 0o644) == nil {
			os.Rename(idxPath+".tmp", idxPath)
		}
	}

	dayRows := []wrongRow{}
	for _, b := range kept {
		if b.Date == date {
			dayRows = append(dayRows, b.Rows...)
		}
	}
	dir := filepath.Join(s.sets, wrongDirName)
	csvPath := filepath.Join(dir, date+".csv")
	if len(dayRows) == 0 {
		os.Remove(csvPath)
		writeJSON(w, map[string]any{"ok": true, "saved": 0})
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	buf.WriteString("\ufeff")
	cw := csv.NewWriter(&buf)
	cw.Write(wrongHeader)
	for _, rw := range dayRows {
		cw.Write([]string{rw.Time, rw.Lesson, rw.No, rw.Zh, rw.Mine, rw.Ref, rw.Verdict, rw.Note})
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := os.WriteFile(csvPath+".tmp", buf.Bytes(), 0o644); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := os.Rename(csvPath+".tmp", csvPath); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "saved": len(rows)})
}

// ---------- 念日语：本机 tts 合成、转 mp3、一句存一个 ----------

func (s *server) audioPath(text string) string {
	h := sha1.Sum([]byte(text))
	return filepath.Join(s.data, "audio", hex.EncodeToString(h[:10])+".mp3")
}

var errTTSDown = errors.New("本机语音合成没开（tts，:8089）")

func (s *server) synth(ctx context.Context, text string) (string, error) {
	p := s.audioPath(text)
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	s.busy.Lock()
	defer s.busy.Unlock()
	if _, err := os.Stat(p); err == nil { // 排队等锁的时候别人已经合好了
		return p, nil
	}
	body, _ := json.Marshal(map[string]string{"Voice": *ttsVoice, "Text": text, "Language": "japanese"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(*ttsURL, "/")+"/api/speak", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", errTTSDown
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return "", fmt.Errorf("语音合成出错：%s", strings.TrimSpace(string(b)))
	}
	wav := p + ".tmp.wav"
	f, err := os.Create(wav)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, resp.Body)
	f.Close()
	defer os.Remove(wav)
	if err != nil {
		return "", err
	}
	tmp := p + ".tmp.mp3"
	if out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-y", "-i", wav, "-ac", "1", "-b:a", "48k", tmp).CombinedOutput(); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("转 mp3 失败：%v %s", err, strings.TrimSpace(string(out)))
	}
	return p, os.Rename(tmp, p)
}

// 后台一句一句合；tts 没开就把队列清了，下回 App 刷新再报上来。
func (s *server) ttsWorker() {
	for range s.wake {
		done, failed := 0, 0
		for {
			s.qmu.Lock()
			if len(s.pending) == 0 {
				s.qmu.Unlock()
				break
			}
			t := s.pending[0]
			s.qmu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			_, err := s.synth(ctx, t)
			cancel()
			s.qmu.Lock()
			s.pending = s.pending[1:]
			delete(s.inq, t)
			if errors.Is(err, errTTSDown) {
				for _, x := range s.pending {
					delete(s.inq, x)
				}
				s.pending = nil
			}
			s.qmu.Unlock()
			if err != nil {
				failed++
				log.Printf("合成失败：%v —— %s", err, t)
			} else {
				done++
			}
		}
		if done+failed > 0 {
			log.Printf("语音合成这一批完了：合好 %d 句，失败 %d 句", done, failed)
		}
	}
}

func cleanSpeech(t string) string {
	t = strings.TrimSpace(t)
	if t == "" || len([]rune(t)) > 300 {
		return ""
	}
	return t
}

// POST /api/tts/batch {texts:[...]}：没合成过的排进队列，马上回。
func (s *server) handleTTSBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var q struct {
		Texts []string `json:"texts"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&q); err != nil {
		writeErr(w, "看不懂")
		return
	}
	have, queued := 0, 0
	s.qmu.Lock()
	for _, t := range q.Texts {
		if t = cleanSpeech(t); t == "" {
			continue
		}
		if _, err := os.Stat(s.audioPath(t)); err == nil {
			have++
			continue
		}
		queued++
		if !s.inq[t] {
			s.inq[t] = true
			s.pending = append(s.pending, t)
		}
	}
	s.qmu.Unlock()
	if queued > 0 {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	writeJSON(w, map[string]any{"have": have, "queued": queued})
}

// GET /api/tts?t=句子 → mp3；没合成过就当场合（显卡冷着要等十几秒）。
func (s *server) handleTTS(w http.ResponseWriter, r *http.Request) {
	t := cleanSpeech(r.URL.Query().Get("t"))
	if t == "" {
		http.Error(w, "没有字", http.StatusBadRequest)
		return
	}
	p, err := s.synth(r.Context(), t)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // 同一句永远是同一段，手机上缓存着断网也能放
	http.ServeContent(w, r, "a.mp3", st.ModTime(), f)
}

// 手机上正在做哪课：App 打开一课就报一声；按钮页「粘语法」照它放。
func (s *server) handleState(w http.ResponseWriter, r *http.Request) {
	p := filepath.Join(s.data, "state.json")
	if r.Method == http.MethodPost {
		var q struct {
			Key  string `json:"key"`
			Name string `json:"name"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&q); err != nil || q.Key == "" {
			writeErr(w, "看不懂")
			return
		}
		b, _ := json.Marshal(map[string]string{"key": q.Key, "name": q.Name, "at": time.Now().Format(time.RFC3339)})
		s.mu.Lock()
		err := os.WriteFile(p, b, 0o644)
		s.mu.Unlock()
		if err != nil {
			writeErr(w, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true})
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		writeJSON(w, map[string]any{})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(b)
}

// ---------- 页面、杂项 ----------

func (s *server) handlePage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	b, err := os.ReadFile(s.page)
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "躺着学的电脑端在跑。页面在手机 App 里。")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, msg string) {
	writeJSON(w, map[string]any{"error": msg})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) { w.code = c; w.ResponseWriter.WriteHeader(c) }

func logged(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{w, 200}
		h.ServeHTTP(sw, r)
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/ping" {
			log.Printf("%s %s %d %s", r.Method, r.URL.Path, sw.code, r.RemoteAddr)
		}
	})
}
