// beici: 背单词——一课一课过「按份拆分」里的词，按「想起来往后挪一格、没想起来明天再来」排哪天复习。
// 日语、英语各起一份（-lang），进度分开记。
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	_ "embed"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mini-tools/cmd/beici/ciju"
)

//go:embed index.html
var indexHTML []byte

// masu.csv：表里写成辞书形的动词（募る、獲得する…）→ 卡片上显示、念的ます形。
// 2026-12-14 用 Janome（IPADIC）定五段／一段后逐条人工核过；另补了 ずる 动词、Janome 切错的 いやす、
// 读音多写了する的 関連。按序号认，原日文对不上（表里改过这个词）就照表里原样显示。
//
//go:embed masu.csv
var masuCSV []byte

type masuForm struct{ orig, ja, kana string }

var masuForms = loadMasu(masuCSV)

func loadMasu(b []byte) map[string]masuForm {
	recs, err := csv.NewReader(bytes.NewReader(b)).ReadAll()
	if err != nil {
		log.Fatalf("内嵌的 masu.csv 读不懂：%v", err)
	}
	m := map[string]masuForm{}
	for _, r := range recs[1:] { // 序号,原日文,日文,假名
		m[r[0]] = masuForm{orig: r[1], ja: r[2], kana: r[3]}
	}
	return m
}

const help = `beici —— 背单词（日语 :8097；加 -lang en 是英语 :8098）

干什么：
  把「日语/词句/按份拆分」里的词一课一课拿来背，哪天复习哪个词它自己排，你只管说「想起来了／没想起来」。
  只考一个方向：看中文，说日语。翻开答案时自动念一遍日语（本机语音合成，提前合好存着）。
  · 学新课：先过第一遍——挑出完全会的（以后不再出现），其余点「要学」。
    要学的当场再考两轮（每轮整课打乱，同一个词跟它上一回至少隔半轮），然后一律明天考。
  · 复习：每个在学的词在五格里的一格：明天 → 隔 2 天 → 隔 4 天 → 隔 8 天 → 隔 16 天。
    想起来了往后挪一格，第五格再想起来就毕业、不再出现；没想起来就回到「明天」，
    这一轮里隔几张再看一次（最多两次；后面剩不到 5 张就不再看，免得几个词原地绕圈）。
    右上角的数和进度条只数头一眼的，再看的那几下两个数都不动。
  · 首页「最近 7 天复习想起来几成」：七成以上＝第一天学得够；不到一半＝第一天过得太快。
  · 一天 3 课新课（页面里的 DAILY）：学够了首页和结束页提示去写句子，回车不再开第 4 课（想学还能点）。
    多学一课不是今天多花几分钟，是往后一个月多出八九十次复习。
  · 一天从凌晨 4 点算起（4 点前学的算前一天）。

键盘（一只手就够，另一只手握鼠标）：
  没翻开时：空格或回车 翻开答案。
  翻开以后：空格＝左边那个（没想起来；第一遍是「要学」），回车＝右边那个（想起来了；第一遍是「完全会」）。
  翻开后 0.3 秒内按的不算，免得连按两下没看答案就过去了。
  R 再听一遍（日语翻开以后才念，英语一出来就念）；E 改这张卡；Z 撤销上一下；Esc 回首页；首页和一轮结束的页面按回车＝点那个大按钮。点日语也能再念一遍。
  日语按 R 或者点一下，念的同时把这个词放进剪贴板（自动念的那遍不放）。

词从哪来：
  -dir 目录（默认 ~/Documents/我太想进步了🥺/日语/词句/按份拆分）里的 NNN.csv，表头要有 序号、份、日文、假名、中文
  （类别 有就显示）。用「序号」认词，「份」就是第几课。以后不用再去表里删会的；哪张写得不对，背的时候按 E 当场改（见下面「改卡片」）。
  中文只有斜杠的（～中に 这种词缀）看中文没法考，跳过。
  动词一律显示成ます形：表里写成辞书形的（募る、獲得する，四百四十来个）按嵌在程序里的对照表 masu.csv
  换成ます形显示、念（募ります、獲得します），五段／一段对着词典核过。原表不动；表里改了那个词、
  日文跟对照表对不上，就照表里原样显示。背的时候哪种形说出来都算想起来。

念日语：
  念的是「假名」那栏（没有才念日文，免得汉字念错），几种说法用「/」隔开的念成「すこし、ちょっと」。
  交给谷歌语音合成（声音 -voice，默认 ja-JP-Chirp3-HD-Achernar；密钥读 -env 文件里的 GOOGLE_TTS_API_KEY，
  默认 ~/go-projects/mini-tools/.env），mp3 存在 -data 下的 audio/，一个读音只合一次、以后都放存着的。
  起服务后后台按课的顺序把所有词合好（-warm=false 关掉；谷歌这个声音一分钟只让合两百来个，所以一秒最多 2.5 个，二十来分钟合完），三千来个词一共一万多字，谷歌每月头 100 万字免费。
  要走梯子：服务单元里设了 HTTPS_PROXY。合不了就不念，不耽误背。

存在哪：
  -data 目录（默认 ~/.local/share/beici）：
    state.json       每个词的状态（完全会／在学的哪一格、哪天考／毕业）和每天复习想起来几个。坏了服务就不起，免得把进度覆盖掉。
    记录/日期.csv    每点一下记一行：时间、序号、课、日文、中文、哪一步、结果、之前、之后、下回哪天。
    audio/           念日语的 mp3，一个读音一个。
    顽固词.json      放进 Tasks 的是哪几条（只有日语那份有，见下面「顽固词」）。
    改过的卡片.csv   在网页上改过哪几张，改前改后各什么样。

英语那份（beici -lang en，单元 beici-en.service，:8098）：
  排法、按键、记录跟日语一样，换的是：词表 ~/Documents/我太想进步了🥺/英语/词句/按份拆分（表头 英文、变化 顶替 日文、假名，
  变化＝不规则动词的过去式这些，只显示不念）、进度 ~/.local/share/beici-en、声音 en-US-Chirp3-HD-Achernar。
  方向反过来：看英文想中文，词一出来就念。会不会只有一条规矩：第一个冒出来的意思，翻开中文里有它就算会，没有算不会。
  所以中文要把常见的意思都列上，不写长得像的词。会不会用交给纸上的句子。
  过新词不按课停：不会的攒够 20 个（页面里的 POOL）就停下来考两轮，也可以点「先学这几个」；
  首页「今天的新词够了」也按这 20 个算，不按 3 课算。攒到一半退出去，下回接着攒，不从零数。
  一起考的这些就是「一批」（state.json 里每个词的 batch，sealed＝考过的最后一批），写句子按批出。
  词按常用程度排，前面的最常用；想直接看后面的，改首页「从第几个接着」那个数，前面没过的留着，后面过完了再接上。
  首页下面那块是「写句子」：勾哪一批，就拿那一批的词现出题（说明在后面）。
  两份的首页右上角可以互相跳。

用法：
  beici                 起日语那份（平时归 systemd 用户单元 beici.service 管，开机自起）
  beici -lang en        起英语那份（beici-en.service）
  浏览器开 http://localhost:8097/ 或 http://localhost:8098/
  -today 2026-12-20     假装今天是这天（测试用）
`

var (
	lang    = flag.String("lang", "ja", "背哪门：ja 日语；en 英语（端口、词表、进度、声音没另写的都换成英语那份）")
	port    = flag.Int("port", 8097, "端口")
	wordDir = flag.String("dir", "~/Documents/我太想进步了🥺/日语/词句/按份拆分", "词表目录（NNN.csv）")
	dataDir = flag.String("data", "~/.local/share/beici", "进度、记录、读音存这儿")
	fakeDay = flag.String("today", "", "假装今天是这天，YYYY-MM-DD（测试用）")
	voice   = flag.String("voice", "ja-JP-Chirp3-HD-Achernar", "念日语用的谷歌声音")
	envFile = flag.String("env", "~/go-projects/mini-tools/.env", "谷歌的密钥文件（念用 GOOGLE_TTS_API_KEY=…，攒词的翻译用 GOOGLE_TRANSLATE_API_KEY=…）")
	warm    = flag.Bool("warm", true, "起服务后在后台把所有词的读音合好")
	enDir   = flag.String("en-dir", "~/Documents/我太想进步了🥺/英语/词句/按份拆分", "攒词：英语的词插进哪份词表（日语那份进程用）")
	enData  = flag.String("en-data", "~/.local/share/beici-en", "攒词：英语的进度在哪，只看不写（日语那份进程用）")
	jaAddr  = flag.String("ja-addr", "http://127.0.0.1:8097", "攒词：日语那份在哪，页面上那块转过去问它（英语那份进程用）")
	tasksTo = flag.String("tasks-list", "日语", "顽固词放进 Google Tasks 的哪个列表；写空就不放（英语那份不放）")
	phoneAt = flag.String("phone", "http://192.168.1.92:8093", "手机上「语音剪贴板」听着的地址：列表动了叫它的单词小组件来拿；写空就不叫")
)

// applyLang：-lang en 时把没另写的开关换成英语那份的默认值。
func applyLang() error {
	if *lang == "ja" {
		return nil
	}
	if *lang != "en" {
		return fmt.Errorf("-lang 只有 ja 和 en，没有 %s", *lang)
	}
	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	for name, v := range map[string]string{
		"port":  "8098",
		"dir":   "~/Documents/我太想进步了🥺/英语/词句/按份拆分",
		"data":  "~/.local/share/beici-en",
		"voice": "en-US-Chirp3-HD-Achernar",

		"tasks-list": "",
	} {
		if !set[name] {
			if err := flag.Set(name, v); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---------- 排日子 ----------

// 五格：在第 i 格的词，下回隔 gaps[i] 天考；新学的进第 0 格（明天）。第 4 格再想起来就毕业。
var gaps = []int{1, 2, 4, 8, 16}

var levelNames = []string{"明天", "隔2天", "隔4天", "隔8天", "隔16天"}

const (
	stKnown    = "known"    // 完全会，不再出现
	stLearning = "learning" // 在学，按格子排日子
	stDone     = "done"     // 毕业，不再出现
)

type wordState struct {
	Status  string `json:"status"`
	Level   int    `json:"level"`
	Due     string `json:"due,omitempty"`     // 下回哪天考
	First   string `json:"first,omitempty"`   // 哪天开始学
	Last    string `json:"last,omitempty"`    // 上回复习是哪天
	Reviews int    `json:"reviews,omitempty"` // 复习考了几回（不算学新课那天的两轮）
	Lapses  int    `json:"lapses,omitempty"`  // 复习时没想起来几回
	Batch   int    `json:"batch,omitempty"`   // 英语：第几批攒的；写句子按批出题
}

// 每天复习（不算学新课那天的两轮、不算「再看一次」）想起来几个、没想起来几个。
type dayStat struct {
	OK  int `json:"ok"`
	Bad int `json:"bad"`
}

func addDays(day string, n int) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.AddDate(0, 0, n).Format("2006-01-02")
}

// studyDay：凌晨 4 点前算前一天，熬夜学的不会被算成第二天。
func studyDay(t time.Time) string { return t.Add(-4 * time.Hour).Format("2006-01-02") }

func today() string {
	if *fakeDay != "" {
		return *fakeDay
	}
	return studyDay(time.Now())
}

func startLearning(day string) wordState {
	return wordState{Status: stLearning, Level: 0, Due: addDays(day, gaps[0]), First: day}
}

// applyReview：复习时想起来往后挪一格（过了最后一格就毕业），没想起来回到第 0 格、明天再考。
func applyReview(ws wordState, ok bool, day string) wordState {
	ws.Reviews++
	ws.Last = day
	if !ok {
		ws.Level = 0
		ws.Lapses++
		ws.Due = addDays(day, gaps[0])
		return ws
	}
	ws.Level++
	if ws.Level >= len(gaps) {
		ws.Status = stDone
		ws.Due = ""
		return ws
	}
	ws.Due = addDays(day, gaps[ws.Level])
	return ws
}

func cellName(ws *wordState) string {
	if ws == nil {
		return "新词"
	}
	switch ws.Status {
	case stKnown:
		return "完全会"
	case stDone:
		return "毕业"
	}
	if ws.Level >= 0 && ws.Level < len(levelNames) {
		return levelNames[ws.Level]
	}
	return ""
}

// ---------- 词表 ----------

type word struct {
	ID   string `json:"id"`
	Part int    `json:"part"`
	Ja   string `json:"ja"`
	Kana string `json:"kana,omitempty"`
	Zh   string `json:"zh"`
	Cat  string `json:"cat,omitempty"`
	Say  string `json:"say,omitempty"` // 念哪几个字
	No   int    `json:"no"`            // 整张词表里排第几个，从 1 数；攒来的不占号，是 0
	// 攒来的词（来源写「攒词」）：排在新词最前面
	Caught bool `json:"caught,omitempty"`
	// 归哪一堆（见 piles.go）：空的跟着课走；片假名、复合词单独背；放句子里的不出卡
	Pile     string `json:"pile,omitempty"`
	Group    int    `json:"group,omitempty"` // 堆里第几组
	seq, row int
}

func usableZh(s string) bool { return strings.Trim(s, "/／ 　") != "" }

// speechText：念假名（读音准，一途 念 いっと 不念 いちず）；「～」去掉，「/」隔开的几种说法中间停一下。
func speechText(ja, kana string) string {
	t := kana
	if t == "" {
		t = ja
	}
	t = strings.NewReplacer("～", "", "〜", "", "/", "、", "／", "、").Replace(t)
	return strings.Trim(strings.TrimSpace(t), "、")
}

// isTable：词表目录里哪些算词表。点开头（正在写的临时文件）、下划线开头的不算。
func isTable(name string) bool {
	return strings.ToLower(filepath.Ext(name)) == ".csv" && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_")
}

func loadWords(dir string) ([]word, int, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0, err
	}
	var words []word
	skipped := 0
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !isTable(name) {
			continue
		}
		ws, sk, err := loadFile(filepath.Join(dir, name))
		if err != nil {
			log.Printf("[跳过] %s：%v", name, err)
			continue
		}
		words = append(words, ws...)
		skipped += sk
	}
	sort.SliceStable(words, func(i, j int) bool {
		if words[i].Part != words[j].Part {
			return words[i].Part < words[j].Part
		}
		if words[i].Caught != words[j].Caught {
			return words[i].Caught
		}
		return words[i].row < words[j].row
	})
	no := 0
	for i := range words {
		if !words[i].Caught { // 攒来的插进来，别的词的号不能跟着变（首页「从第几个接着」存的就是号）
			no++
			words[i].No = no
		}
	}
	applyPiles(dir, words)
	return words, skipped, nil
}

// lastNo：词表里排到第几个（攒来的不算）。
func lastNo(words []word) int {
	n := 0
	for _, w := range words {
		n = max(n, w.No)
	}
	return n
}

func loadFile(path string) ([]word, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\ufeff")))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		return nil, 0, err
	}
	if len(recs) == 0 {
		return nil, 0, nil
	}
	col := map[string]int{}
	for i, h := range recs[0] {
		col[strings.TrimSpace(h)] = i
	}
	ansCol, sideCol := "日文", "假名"
	_, english := col["英文"]
	if english { // 英语词表：英文、变化（不规则动词的过去式、英式拼法，只显示不念）
		ansCol, sideCol = "英文", "变化"
	}
	for _, need := range []string{"序号", ansCol, "中文"} {
		if _, ok := col[need]; !ok {
			return nil, 0, fmt.Errorf("表头缺「%s」", need)
		}
	}
	get := func(rec []string, name string) string {
		i, ok := col[name]
		if !ok || i >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[i])
	}
	// 「份」没写就用文件名开头的数字
	filePart := 0
	base := filepath.Base(path)
	for i := 0; i < len(base) && base[i] >= '0' && base[i] <= '9'; i++ {
		filePart = filePart*10 + int(base[i]-'0')
	}
	var out []word
	skipped := 0
	for i, rec := range recs[1:] {
		id, ja := get(rec, "序号"), get(rec, ansCol)
		if id == "" || ja == "" {
			continue
		}
		zh := get(rec, "中文")
		if !usableZh(zh) {
			skipped++
			continue
		}
		part, err := strconv.Atoi(get(rec, "份"))
		if err != nil || part == 0 {
			part = filePart
		}
		kana := get(rec, sideCol)
		if m, ok := masuForms[id]; ok && m.orig == ja {
			ja, kana = m.ja, m.kana
		}
		if kana == ja {
			kana = ""
		}
		say := speechText(ja, kana)
		if english {
			say = strings.ReplaceAll(ja, "/", ", ")
		}
		out = append(out, word{ID: id, Part: part, Ja: ja, Kana: kana, Zh: zh, Cat: get(rec, "类别"), Say: say,
			Caught: get(rec, "来源") == caughtSrc, row: i})
	}
	return out, skipped, nil
}

// ---------- 服务 ----------

type undoEntry struct {
	ID     string
	Prev   *wordState // nil＝这个词原来没记录
	Review bool       // 是复习那一下：撤的时候把当天想起来几个也退回去
	OK     bool
	Day    string
}

type server struct {
	dir, data string
	mu        sync.Mutex
	state     map[string]*wordState
	days      map[string]*dayStat
	from      int        // 英语：从第几个词开始过，0＝从头（首页可以改）
	sealed    int        // 英语：考过两轮的最后一批是第几批；正在攒的是 sealed+1
	last      *undoEntry // 只记最近一下改了状态的（第一遍、复习）；当天两轮和「再看一次」不改状态
	ttsKey    string     // 谷歌语音合成的密钥；空的就不念
	hard      *hard      // 顽固词放进 Tasks；nil＝不放
}

func (s *server) statePath() string { return filepath.Join(s.data, "state.json") }

type stateFile struct {
	Words map[string]*wordState `json:"words"`
	Days  map[string]*dayStat   `json:"days,omitempty"`
	From  int                   `json:"from,omitempty"`
	// 英语：过新词时标了「不会」的归进正在攒的那一批，一开始考两轮这批就封口，下一个不会的归下一批。
	Sealed int `json:"sealed,omitempty"`
}

func (s *server) load() error {
	s.state, s.days = map[string]*wordState{}, map[string]*dayStat{}
	b, err := os.ReadFile(s.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var f stateFile
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("%s 读不懂（%v），先别动它，找我看看", s.statePath(), err)
	}
	if f.Words != nil {
		s.state = f.Words
	}
	if f.Days != nil {
		s.days = f.Days
	}
	s.from, s.sealed = f.From, f.Sealed
	return nil
}

func (s *server) save() error {
	b, err := json.MarshalIndent(stateFile{Words: s.state, Days: s.days, From: s.from, Sealed: s.sealed}, "", " ")
	if err != nil {
		return err
	}
	tmp := s.statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.statePath())
}

func (s *server) day(d string) *dayStat {
	if s.days[d] == nil {
		s.days[d] = &dayStat{}
	}
	return s.days[d]
}

func (s *server) words() ([]word, int) {
	ws, skipped, err := loadWords(s.dir)
	if err != nil {
		log.Printf("读词表：%v", err)
	}
	return ws, skipped
}

func (s *server) find(id string) (word, bool) {
	ws, _ := s.words()
	for _, w := range ws {
		if w.ID == id {
			return w, true
		}
	}
	return word{}, false
}

func logHeader() []string {
	ans := "日文"
	if *lang == "en" {
		ans = "英文"
	}
	return []string{"时间", "序号", "课", ans, "中文", "哪一步", "结果", "之前", "之后", "下回哪天"}
}

func (s *server) logLine(w word, step, result string, before, after *wordState) {
	due := ""
	if after != nil {
		due = after.Due
	}
	s.logRow([]string{time.Now().Format("15:04:05"), w.ID, strconv.Itoa(w.Part), w.Ja, w.Zh, step, result, cellName(before), cellName(after), due})
}

func (s *server) logRow(row []string) {
	dir := filepath.Join(s.data, "记录")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("记录目录建不了：%v", err)
		return
	}
	path := filepath.Join(dir, today()+".csv")
	_, statErr := os.Stat(path)
	isNew := errors.Is(statErr, os.ErrNotExist)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("记录写不了：%v", err)
		return
	}
	defer f.Close()
	if isNew {
		f.WriteString("\ufeff")
	}
	cw := csv.NewWriter(f)
	if isNew {
		cw.Write(logHeader())
	}
	cw.Write(row)
	cw.Flush()
}

func clone(ws *wordState) *wordState {
	if ws == nil {
		return nil
	}
	c := *ws
	return &c
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func readBody(r *http.Request, v any) error {
	if r.Method != http.MethodPost {
		return errors.New("要用 POST")
	}
	return json.NewDecoder(r.Body).Decode(v)
}

type nextLesson struct {
	Part int `json:"part"`
	Left int `json:"left"` // 这课还没过的
	Size int `json:"size"` // 这课一共几个
	No   int `json:"no"`   // 第一个没过的词在整张词表里排第几（攒来的不算）
	// 头几个是攒来的
	Caught int `json:"caught,omitempty"`
}

func (s *server) handleHome(w http.ResponseWriter, r *http.Request) {
	words, skipped := s.words()
	t := today()
	tm := addDays(t, 1)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := struct {
		Today    string      `json:"today"`
		Due      int         `json:"due"`
		Tomorrow int         `json:"tomorrow"`
		Total    int         `json:"total"`
		Known    int         `json:"known"`
		Learning int         `json:"learning"`
		Done     int         `json:"done"`
		Fresh    int         `json:"fresh"`
		Skipped  int         `json:"skipped"`
		Next     *nextLesson `json:"next"`
		Recent   dayStat     `json:"recent"`          // 最近 7 天（含今天）复习想起来几个、没想起来几个
		TodayNew int         `json:"todayParts"`      // 今天开了几课新课（有词是今天过第一遍的课）
		TodayGot int         `json:"todayWords"`      // 今天新学了几个词（英语按这个算够不够）
		Pool     int         `json:"pool"`            // 英语：正在攒的这批有几个，还没考两轮
		Again    *againCount `json:"again,omitempty"` // 日语：明天要考的，今天能先过一遍
		Piles    []pileOut   `json:"piles,omitempty"` // 日语：单独背的那几堆
		InSents  int         `json:"inSents"`         // 日语：放句子里学、不出卡的有几个
	}{Today: t, Total: lastNo(words), Skipped: skipped}
	left, size, caught := map[int]int{}, map[int]int{}, map[int]int{}
	todayParts := map[int]bool{}
	for _, wd := range words {
		st, inLesson := s.state[wd.ID], wd.Pile == ""
		if inLesson {
			size[wd.Part]++
		}
		if st != nil && st.Batch > s.sealed {
			out.Pool++
		}
		if st != nil && st.First == t {
			if inLesson { // 单独背的那几堆不算在一天几课里
				todayParts[wd.Part] = true
			}
			if st.Status == stLearning {
				out.TodayGot++
			}
		}
		switch {
		case st == nil && !inLesson && !isPile(wd.Pile):
			out.InSents++
		case st == nil && !inLesson:
			out.Fresh++
		case st == nil:
			out.Fresh++
			left[wd.Part]++
			if wd.Caught {
				caught[wd.Part]++
			}
		case st.Status == stKnown:
			out.Known++
		case st.Status == stDone:
			out.Done++
		default:
			out.Learning++
			if st.Due <= t {
				out.Due++
			} else if st.Due == tm {
				out.Tomorrow++
			}
		}
	}
	for _, wd := range words { // words 按课排好了，第一个还有没过的词的课就是下一课
		if left[wd.Part] > 0 {
			out.Next = &nextLesson{Part: wd.Part, Left: left[wd.Part], Size: size[wd.Part], Caught: caught[wd.Part]}
			for i, w := range unseen(words, s.state, s.from) {
				if !w.Caught {
					out.Next.No = w.No
					break
				}
				if *lang == "en" { // 英语不按课，攒来的全在最前面
					out.Next.Caught = i + 1
				}
			}
			break
		}
	}
	for i := 0; i < 7; i++ {
		if d := s.days[addDays(t, -i)]; d != nil {
			out.Recent.OK += d.OK
			out.Recent.Bad += d.Bad
		}
	}
	out.TodayNew = len(todayParts)
	if *lang != "en" {
		if all, left := s.againWords(words); len(all) > 0 {
			out.Again = &againCount{N: len(all), Left: len(left)}
		}
		out.Piles = s.homePiles(words)
	}
	writeJSON(w, out)
}

type wordOut struct {
	word
	Level  int `json:"level"`
	Lapses int `json:"lapses,omitempty"`
}

func (s *server) handleReview(w http.ResponseWriter, r *http.Request) {
	words, _ := s.words()
	t := today()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []wordOut{}
	for _, wd := range words {
		if st := s.state[wd.ID]; st != nil && st.Status == stLearning && st.Due <= t {
			out = append(out, wordOut{word: wd, Level: st.Level, Lapses: st.Lapses})
		}
	}
	writeJSON(w, out)
}

// unseen：没过过的词，按先后（分出去的那几堆不算）。攒来的最前面；然后从第 from 个往后数，后面的没了再接上前面跳过去的。
func unseen(words []word, state map[string]*wordState, from int) []word {
	var caught, after, before []word
	for _, w := range words {
		switch {
		case state[w.ID] != nil || w.Pile != "":
		case w.Caught:
			caught = append(caught, w)
		case w.No >= from:
			after = append(after, w)
		default:
			before = append(before, w)
		}
	}
	return append(append(caught, after...), before...)
}

// POST /api/from {no}：从第几个词开始过。
func (s *server) handleFrom(w http.ResponseWriter, r *http.Request) {
	var in struct {
		No int `json:"no"`
	}
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	words, _ := s.words()
	if n := lastNo(words); in.No < 1 || in.No > n {
		fail(w, http.StatusBadRequest, fmt.Sprintf("一共 %d 个词，填 1～%d", n, n))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.from
	s.from = in.No
	if err := s.save(); err != nil {
		s.from = old
		fail(w, http.StatusInternalServerError, "存不上："+err.Error())
		return
	}
	writeJSON(w, map[string]int{"from": s.from})
}

func (s *server) handleLesson(w http.ResponseWriter, r *http.Request) {
	if p := r.URL.Query().Get("pile"); p != "" {
		s.pileLesson(w, p)
		return
	}
	words, _ := s.words()
	s.mu.Lock()
	defer s.mu.Unlock()
	part, size := 0, 0
	for _, wd := range words {
		if s.state[wd.ID] == nil && wd.Pile == "" {
			part = wd.Part
			break
		}
	}
	out := struct {
		Part  int    `json:"part"`
		Size  int    `json:"size"`
		Words []word `json:"words"`
		Pool  []word `json:"pool,omitempty"` // 上回过到一半退出去、还没考的，接着考（英语是接着攒）
	}{Words: []word{}}
	if *lang == "en" { // 英语不按课停：没过的词按顺序给一长串，页面攒够生词自己停
		for _, wd := range words {
			if st := s.state[wd.ID]; st != nil && st.Batch == s.sealed+1 {
				out.Pool = append(out.Pool, wd)
			}
		}
		u := unseen(words, s.state, s.from)
		out.Words = append(out.Words, u[:min(300, len(u))]...)
		out.Part, out.Size = part, len(out.Words)
		writeJSON(w, out)
		return
	}
	if part == 0 {
		writeJSON(w, out)
		return
	}
	for _, wd := range words {
		if wd.Part != part || wd.Pile != "" {
			continue
		}
		size++
		if st := s.state[wd.ID]; st == nil {
			out.Words = append(out.Words, wd)
		} else if st.Status == stLearning && st.First == today() && st.Reviews == 0 {
			// 这一课过到一半退出去了：前面今天标「要学」的还没考两轮，带回去一块考
			out.Pool = append(out.Pool, wd)
		}
	}
	out.Part, out.Size = part, size
	writeJSON(w, out)
}

// 第一遍：完全会 / 要学
func (s *server) handleMark(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID     string `json:"id"`
		Action string `json:"action"` // known / learn
	}
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	wd, ok := s.find(in.ID)
	if !ok {
		fail(w, http.StatusNotFound, "词表里没有序号 "+in.ID)
		return
	}
	t := today()
	var ns wordState
	result := ""
	switch in.Action {
	case "known":
		ns = wordState{Status: stKnown, First: t}
		result = "完全会"
	case "learn":
		ns = startLearning(t)
		result = "要学"
	default:
		fail(w, http.StatusBadRequest, "action 只能是 known 或 learn")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if *lang == "en" && ns.Status == stLearning {
		ns.Batch = s.sealed + 1
	}
	prev := clone(s.state[in.ID])
	s.state[in.ID] = &ns
	if err := s.save(); err != nil {
		s.state[in.ID] = prev
		if prev == nil {
			delete(s.state, in.ID)
		}
		fail(w, http.StatusInternalServerError, "存不上："+err.Error())
		return
	}
	s.last = &undoEntry{ID: in.ID, Prev: prev}
	s.logLine(wd, "第一遍", result, prev, &ns)
	writeJSON(w, ns)
}

var stepNames = map[string]string{"round1": "第1轮", "round2": "第2轮", "relearn": "再看一次", "review": "复习"}

func (s *server) handleAnswer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID   string `json:"id"`
		OK   bool   `json:"ok"`
		Step string `json:"step"`
	}
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	stepName, known := stepNames[in.Step]
	if !known {
		fail(w, http.StatusBadRequest, "step 不认识："+in.Step)
		return
	}
	wd, ok := s.find(in.ID)
	if !ok {
		fail(w, http.StatusNotFound, "词表里没有序号 "+in.ID)
		return
	}
	result := "没想起来"
	if in.OK {
		result = "想起来了"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.state[in.ID]
	if in.Step != "review" { // 当天两轮、再看一次：只记一笔，不挪格子
		if cur != nil && cur.Batch > s.sealed && in.Step == "round1" { // 开始考这一批了：封口
			old := s.sealed
			s.sealed = cur.Batch
			if err := s.save(); err != nil {
				s.sealed = old
				fail(w, http.StatusInternalServerError, "存不上："+err.Error())
				return
			}
		}
		s.last = nil
		s.logLine(wd, stepName, result, cur, cur)
		if cur == nil {
			writeJSON(w, map[string]any{})
			return
		}
		writeJSON(w, cur)
		return
	}
	if cur == nil || cur.Status != stLearning {
		fail(w, http.StatusConflict, "「"+wd.Ja+"」不在复习里（"+cellName(cur)+"）")
		return
	}
	t := today()
	if cur.Due > t { // 两个窗口开着、同一个词点了两回，第二回别再往后挪
		fail(w, http.StatusConflict, "「"+wd.Ja+"」"+cur.Due+" 才到日子，刚才已经记过了")
		return
	}
	prev := clone(cur)
	ns := applyReview(*cur, in.OK, t)
	s.state[in.ID] = &ns
	d := s.day(t)
	if in.OK {
		d.OK++
	} else {
		d.Bad++
	}
	if err := s.save(); err != nil {
		s.state[in.ID] = prev
		if in.OK {
			d.OK--
		} else {
			d.Bad--
		}
		fail(w, http.StatusInternalServerError, "存不上："+err.Error())
		return
	}
	s.last = &undoEntry{ID: in.ID, Prev: prev, Review: true, OK: in.OK, Day: t}
	s.logLine(wd, stepName, result, prev, &ns)
	if s.hard != nil {
		s.hard.later(s.hard.idle)
	}
	writeJSON(w, ns)
}

func (s *server) handleUndo(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
	}
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.last
	if u == nil || u.ID != in.ID {
		fail(w, http.StatusConflict, "没有能撤的")
		return
	}
	cur := clone(s.state[in.ID])
	if u.Prev == nil {
		delete(s.state, in.ID)
	} else {
		s.state[in.ID] = clone(u.Prev)
	}
	if u.Review {
		d := s.day(u.Day)
		if u.OK {
			d.OK--
		} else {
			d.Bad--
		}
	}
	if err := s.save(); err != nil {
		if cur == nil {
			delete(s.state, in.ID)
		} else {
			s.state[in.ID] = cur
		}
		if u.Review {
			d := s.day(u.Day)
			if u.OK {
				d.OK++
			} else {
				d.Bad++
			}
		}
		fail(w, http.StatusInternalServerError, "存不上："+err.Error())
		return
	}
	if wd, ok := s.find(in.ID); ok {
		s.logLine(wd, "撤销", "", cur, s.state[in.ID])
	}
	if u.Review && s.hard != nil {
		s.hard.later(s.hard.idle)
	}
	s.last = nil
	writeJSON(w, map[string]bool{"ok": true})
}

// ---------- 念：谷歌语音合成，一个读音合一次、存成 mp3 ----------

// voiceLang：声音名字开头就是语言（ja-JP-Chirp3-… → ja-JP）。
func voiceLang(v string) string {
	if p := strings.SplitN(v, "-", 3); len(p) == 3 {
		return p[0] + "-" + p[1]
	}
	return "ja-JP"
}

func (s *server) audioPath(text string) string {
	h := sha1.Sum([]byte(*voice + "|" + text)) // 换了声音就是另一份
	return filepath.Join(s.data, "audio", hex.EncodeToString(h[:10])+".mp3")
}

var errNoKey = errors.New("没有谷歌语音合成的密钥")

// errBadKey：密钥不对、没开这个 API 这类，重试也没用。
type errBadKey struct{ msg string }

func (e errBadKey) Error() string { return e.msg }

// errRateLimited：撞上谷歌每分钟的限额（429），歇一会儿就好，不算失败。
type errRateLimited struct{ msg string }

func (e errRateLimited) Error() string { return e.msg }

func (s *server) synth(ctx context.Context, text string) (string, error) {
	p := s.audioPath(text)
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	if s.ttsKey == "" {
		return "", errNoKey
	}
	body, _ := json.Marshal(map[string]any{
		"input":       map[string]string{"text": text},
		"voice":       map[string]string{"languageCode": voiceLang(*voice), "name": *voice},
		"audioConfig": map[string]string{"audioEncoding": "MP3"},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://texttospeech.googleapis.com/v1/text:synthesize?key="+s.ttsKey, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req) // 走 HTTPS_PROXY（梯子）
	if err != nil {
		return "", fmt.Errorf("连不上谷歌：%v", strings.ReplaceAll(err.Error(), s.ttsKey, "…"))
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("谷歌语音合成 %d：%s", resp.StatusCode, strings.TrimSpace(string(b[:min(len(b), 300)])))
		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusForbidden, http.StatusUnauthorized:
			return "", errBadKey{msg}
		case http.StatusTooManyRequests:
			return "", errRateLimited{msg}
		}
		return "", errors.New(msg)
	}
	var out struct {
		AudioContent string `json:"audioContent"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.AudioContent == "" {
		return "", fmt.Errorf("谷歌回的看不懂：%v", err)
	}
	mp3, err := base64.StdEncoding.DecodeString(out.AudioContent)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-*.mp3") // 后台和当场合可能撞上同一个词，各写各的临时文件
	if err != nil {
		return "", err
	}
	_, err = f.Write(mp3)
	f.Close()
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	os.Chmod(f.Name(), 0o644)
	return p, os.Rename(f.Name(), p)
}

// readKey：从 .env 里找 名字=…（环境变量里有就用环境变量的）。
func readKey(path, name string) string {
	if k := strings.TrimSpace(os.Getenv(name)); k != "" {
		return k
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		line = strings.TrimPrefix(line, "export ")
		if k, ok := strings.CutPrefix(line, name+"="); ok {
			return strings.Trim(strings.TrimSpace(k), `"'`)
		}
	}
	return ""
}

// GET /api/audio?t=读音 → mp3；没合好就当场合。
func (s *server) handleAudio(w http.ResponseWriter, r *http.Request) {
	t := strings.TrimSpace(r.URL.Query().Get("t"))
	if t == "" || len([]rune(t)) > 80 {
		fail(w, http.StatusBadRequest, "没有字")
		return
	}
	p, err := s.synth(r.Context(), t)
	if err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	f, err := os.Open(p)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // 同一个读音永远是同一段
	http.ServeContent(w, r, "a.mp3", st.ModTime(), f)
}

// synthPatient：后台合一个，撞上每分钟的限额就歇一分钟再来。
func (s *server) synthPatient(t string) error {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		_, err := s.synth(ctx, t)
		cancel()
		var limited errRateLimited
		if !errors.As(err, &limited) {
			return err
		}
		time.Sleep(65 * time.Second)
	}
}

// 后台按课的顺序把还没合的读音合好。谷歌这个声音一分钟只让合两百来个，所以全局一秒最多 2.5 个；
// 撞上限额就歇一分钟接着来（不算失败）；连不上等 2 分钟重试，同一个词三次不行就跳过（翻开时再当场合）；密钥不对直接停。
func (s *server) warmAudio() {
	if s.ttsKey == "" {
		log.Printf("后台合成读音：%v（%s），不念", errNoKey, expand(*envFile))
		return
	}
	words, _ := s.words()
	seen := map[string]bool{}
	var todo []string
	chars := 0
	for _, w := range words {
		if w.Say == "" || seen[w.Say] {
			continue
		}
		seen[w.Say] = true
		if _, err := os.Stat(s.audioPath(w.Say)); err != nil {
			todo = append(todo, w.Say)
			chars += len([]rune(w.Say))
		}
	}
	if len(todo) == 0 {
		return
	}
	log.Printf("后台合成读音：还差 %d 个，共 %d 字", len(todo), chars)
	start := time.Now()
	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()
	jobs := make(chan string)
	var mu sync.Mutex
	done, failed, stop := 0, 0, false
	var wg sync.WaitGroup
	for n := 0; n < 2; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				tries := 0
				for {
					mu.Lock()
					quit := stop
					mu.Unlock()
					if quit {
						break
					}
					<-tick.C
					ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
					_, err := s.synth(ctx, t)
					cancel()
					var bad errBadKey
					var limited errRateLimited
					if errors.As(err, &limited) {
						log.Printf("后台合成读音：撞上谷歌每分钟的限额，歇一分钟（已合好 %d 个）", done)
						time.Sleep(65 * time.Second)
						continue
					}
					mu.Lock()
					if err == nil {
						done++
						if done%500 == 0 {
							log.Printf("后台合成读音：合好 %d/%d，用了 %v", done, len(todo), time.Since(start).Round(time.Second))
						}
					} else if errors.As(err, &bad) {
						if !stop {
							log.Printf("后台合成读音停了：%v", err)
						}
						stop = true
					} else {
						tries++
						if tries < 3 {
							mu.Unlock()
							log.Printf("合成失败（第 %d 次，2 分钟后再试）：%v —— %s", tries, err, t)
							time.Sleep(2 * time.Minute)
							continue
						}
						failed++
						log.Printf("合成失败，跳过（翻开时再当场合）：%v —— %s", err, t)
					}
					mu.Unlock()
					break
				}
			}
		}()
	}
	for _, t := range todo {
		jobs <- t
	}
	close(jobs)
	wg.Wait()
	log.Printf("后台合成读音完了：合好 %d 个，失败 %d 个，用了 %v", done, failed, time.Since(start).Round(time.Second))
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(c int) { r.code = c; r.ResponseWriter.WriteHeader(c) }

func logged(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			h.ServeHTTP(w, r)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, code: 200}
		start := time.Now()
		h.ServeHTTP(rec, r)
		if rec.code >= 400 {
			log.Printf("%s %s → %d（%v）", r.Method, r.URL.Path, rec.code, time.Since(start).Round(time.Millisecond))
		}
	})
}

func expand(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func main() {
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, help, "\n", editHelp, "\n", againHelp, "\n", pilesHelp, "\n", sentsHelp, "\n", hardHelp, "\n", phoneHelp, "\n", zanciHelp, "\n", ciju.Help, "\n", ciju.HelpEn, "\n开关：\n")
		flag.PrintDefaults()
	}
	for _, a := range os.Args[1:] {
		if a == "help" {
			flag.Usage()
			return
		}
	}
	flag.Parse()
	if err := applyLang(); err != nil {
		log.Fatal(err)
	}
	if *fakeDay != "" {
		if _, err := time.Parse("2006-01-02", *fakeDay); err != nil {
			log.Fatalf("-today 要写成 2026-12-20 这样：%v", err)
		}
	}

	s := &server{dir: expand(*wordDir), data: expand(*dataDir), ttsKey: readKey(expand(*envFile), "GOOGLE_TTS_API_KEY")}
	if err := os.MkdirAll(filepath.Join(s.data, "audio"), 0o755); err != nil {
		log.Fatalf("建不了数据目录：%v", err)
	}
	if err := s.load(); err != nil {
		log.Fatalf("进度读不了：%v", err)
	}
	words, skipped := s.words()
	log.Printf("背单词 在 0.0.0.0:%d；词表 %s（%d 个词，跳过 %d 个没中文的）；进度 %s（%d 个有记录）",
		*port, s.dir, len(words), skipped, s.statePath(), len(s.state))
	if *warm {
		go s.warmAudio()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/home", s.handleHome)
	mux.HandleFunc("/api/review", s.handleReview)
	mux.HandleFunc("/api/lesson", s.handleLesson)
	mux.HandleFunc("/api/from", s.handleFrom)
	mux.HandleFunc("/api/mark", s.handleMark)
	mux.HandleFunc("/api/answer", s.handleAnswer)
	mux.HandleFunc("/api/undo", s.handleUndo)
	mux.HandleFunc("/api/edit", s.handleEdit)
	mux.HandleFunc("/api/audio", s.handleAudio)
	if *tasksTo != "" {
		s.hard = newHard(s, *tasksTo)
		mux.HandleFunc("/api/hard", s.hard.handle)
		ph := &phone{h: s.hard, url: *phoneAt}
		s.hard.changed = ph.changed
		ph.register(mux)
		s.hard.later(20 * time.Second) // 上回没放成就停了的，补上
	}
	// 词句加量／写句子：日语（英语）目录＝按份拆分往上两层；「完全会」直接读背单词自己的进度文件
	cc := ciju.Defaults()
	cc.Dir = filepath.Dir(filepath.Dir(s.dir))
	cc.Beici = s.statePath()
	page := indexHTML
	if *lang == "en" {
		cc.Data = filepath.Join(s.data, "work")
		ciju.RegisterEn(mux, cc)
		page = bytes.Replace(page, []byte("const LANG = 'ja';"), []byte("const LANG = 'en';"), 1)
		if err := zanciProxy(mux, *jaAddr); err != nil {
			log.Fatalf("-ja-addr 不对：%v", err)
		}
	} else {
		ciju.Register(mux, cc)
		mux.HandleFunc("/api/again", s.handleAgain)
		if q, err := newSents(s); err != nil { // 坏了不耽误背词
			log.Printf("句子没起来：%v", err)
			mux.HandleFunc("/api/sents", func(w http.ResponseWriter, r *http.Request) { fail(w, http.StatusInternalServerError, err.Error()) })
		} else {
			mux.HandleFunc("/api/sents", q.handle)
		}
		if z, err := newZanci(s, expand(*enDir), expand(*enData)); err != nil { // 攒词坏了不耽误背
			log.Printf("攒词没起来：%v", err)
			mux.HandleFunc("/api/zanci/", func(w http.ResponseWriter, r *http.Request) { fail(w, http.StatusInternalServerError, err.Error()) })
			mux.HandleFunc("/api/zanci", func(w http.ResponseWriter, r *http.Request) { fail(w, http.StatusInternalServerError, err.Error()) })
		} else {
			z.register(mux)
			go z.nightly()
			go keepWarm()
		}
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(page)
	})
	log.Fatal(http.ListenAndServe(fmt.Sprintf("0.0.0.0:%d", *port), logged(mux)))
}
