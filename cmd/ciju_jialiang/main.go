// ciju_jialiang: 词句加量——网页上选一课、填句数，让 Gemini（agy 命令行）照这课的词出中译日句子，
// 排成跟「词句」一样的 A4 PDF，直接送打印机。
package main

import (
	"bytes"
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"
)

//go:embed index.html
var indexHTML []byte

//go:embed prompt.txt
var promptText string

var promptTmpl = template.Must(template.New("prompt").Parse(promptText))

const help = `ciju_jialiang —— 词句加量（默认 :8098）

干什么：
  网页上选一课、填句数，点「出题并打印」（回车也行），然后不用管：
  1. 从「日语/词句/按份拆分/NNN.csv」取这一课的词，去掉背单词（beici）里标了「完全会」的，
     词序.csv 里这一课、但按份拆分里已经删掉的词，也当成他会的；
  2. 让 Gemini（agy 命令行，默认模型 gemini-4-carbon-high）照固定要求出中译日句子：
     一句一个目标词，句数按词平均摊，格式跟词句一样；交回来的看不懂或句数差一成以上，自动重出一回；
  3. 存成 日语/词句加量/NNN.csv（同一课再出一次存成 NNN_2.csv、NNN_3.csv…，不盖旧的），
     排成跟词句一样的 A4 PDF 存进 日语/词句加量/打印/NNN.pdf，送打印机，
     送出去以后往 ~/temp/打印过的/ 存一份 词句加量_NNN.csv。
  不经过人工检查。一课 100 句大约 8 分钟，几课可以同时出。

开关：
  -port     端口（默认 8098，监听 0.0.0.0，手机上也能开 PDF）
  -dir      日语目录（默认 ~/Documents/我太想进步了🥺/日语）
  -beici    背单词进度文件（默认 ~/.local/share/beici/state.json），读不到就当没有完全会的
  -model    agy 用的模型（默认 gemini-4-carbon-high；别用 hydrogen）
  -agy      agy 路径（默认 ~/.local/bin/agy）
  -printer  打印机队列名（默认 Lenovo_L100W_AF_8F_1C）
  -printed  打过的 CSV 快照目录（默认 ~/temp/打印过的）
  -data     工作目录（默认 ~/.local/share/ciju_jialiang），每次出题一个子目录，
            里面有发给 Gemini 的 prompt.txt、它原样交回来的 out.txt 和 err.txt，出问题先看这里

出题要求在嵌进程序的 prompt.txt 里，改要求就改那个文件再重新装。

依赖：
  agy（要已登录；从国内连 Gemini 要走梯子，systemd 单元里设了 HTTPS_PROXY）、chromium（出 PDF）、lp（打印）。
  打印机没开（队列不在）时 lp 会失败：PDF 和 CSV 照样存好，页面上写「没打出来」。
`

type config struct {
	port, dir, beici, model, agy, printer, printed, data string
}

var cfg config

func home(p string) string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, p)
}

func main() {
	flag.Usage = func() { fmt.Fprint(os.Stderr, help) }
	flag.StringVar(&cfg.port, "port", "8098", "端口")
	flag.StringVar(&cfg.dir, "dir", home("Documents/我太想进步了🥺/日语"), "日语目录")
	flag.StringVar(&cfg.beici, "beici", home(".local/share/beici/state.json"), "背单词进度")
	flag.StringVar(&cfg.model, "model", "gemini-4-carbon-high", "agy 模型")
	flag.StringVar(&cfg.agy, "agy", home(".local/bin/agy"), "agy 路径")
	flag.StringVar(&cfg.printer, "printer", "Lenovo_L100W_AF_8F_1C", "打印机队列名")
	flag.StringVar(&cfg.printed, "printed", home("temp/打印过的"), "打过的 CSV 快照目录")
	flag.StringVar(&cfg.data, "data", home(".local/share/ciju_jialiang"), "工作目录")
	flag.Parse()
	for _, b := range []string{cfg.agy, "chromium", "lp"} {
		if _, err := exec.LookPath(b); err != nil {
			log.Fatalf("找不到 %s：%v", b, err)
		}
	}
	if err := os.MkdirAll(cfg.data, 0o755); err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	mux.HandleFunc("GET /api/lessons", apiLessons)
	mux.HandleFunc("GET /api/jobs", apiJobs)
	mux.HandleFunc("POST /api/run", apiRun)
	mux.HandleFunc("GET /pdf/{name}", servePDF)
	log.Printf("词句加量：http://127.0.0.1:%s", cfg.port)
	log.Fatal(http.ListenAndServe("0.0.0.0:"+cfg.port, mux))
}

// ---------- 词表 ----------

type vocab struct{ ID, Ja, Kana, Zh string }

func readCSV(path string) ([]map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = bytes.TrimPrefix(b, []byte("\uFEFF"))
	r := csv.NewReader(bytes.NewReader(b))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		return nil, errors.New("空文件")
	}
	head := recs[0]
	var out []map[string]string
	for _, rec := range recs[1:] {
		m := map[string]string{}
		for i, h := range head {
			if i < len(rec) {
				m[strings.TrimSpace(h)] = strings.TrimSpace(rec[i])
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func lessonPath(part int) string {
	return filepath.Join(cfg.dir, "词句", "按份拆分", fmt.Sprintf("%03d.csv", part))
}

// knownIDs：背单词里标了「完全会」的词（按序号）。
func knownIDs() map[string]bool {
	var st struct {
		Words map[string]struct {
			Status string `json:"status"`
		} `json:"words"`
	}
	m := map[string]bool{}
	b, err := os.ReadFile(cfg.beici)
	if err != nil {
		return m
	}
	if json.Unmarshal(b, &st) != nil {
		return m
	}
	for id, w := range st.Words {
		if w.Status == "known" {
			m[id] = true
		}
	}
	return m
}

// lessonWords：这课要练的词，和这课里他已经会的词（背单词里完全会的＋按份拆分里删掉的）。
func lessonWords(part int, kn map[string]bool, order []map[string]string) (targets []vocab, known []string, err error) {
	rows, err := readCSV(lessonPath(part))
	if err != nil {
		return nil, nil, err
	}
	inFile := map[string]bool{}
	for _, r := range rows {
		v := vocab{r["序号"], r["日文"], r["假名"], r["中文"]}
		if v.Ja == "" {
			continue
		}
		inFile[v.ID] = true
		if kn[v.ID] {
			known = append(known, v.Ja)
			continue
		}
		targets = append(targets, v)
	}
	for _, r := range order {
		if r["份"] == strconv.Itoa(part) && r["日文"] != "" && !inFile[r["序号"]] {
			known = append(known, r["日文"])
		}
	}
	return targets, known, nil
}

func wordOrder() []map[string]string {
	rows, _ := readCSV(filepath.Join(cfg.dir, "词句", "词序.csv"))
	return rows
}

// counts：total 句摊给 n 个词，前面几个多一句。
func counts(n, total int) []int {
	c := make([]int, n)
	for i := range c {
		c[i] = total / n
		if i < total%n {
			c[i]++
		}
	}
	return c
}

func buildPrompt(part, total int, targets []vocab, known []string) string {
	c := counts(len(targets), total)
	var w strings.Builder
	for i, v := range targets {
		kana := v.Kana
		if kana == "" || kana == v.Ja {
			kana = ""
		} else {
			kana = "（" + kana + "）"
		}
		fmt.Fprintf(&w, "- %s%s：%s —— %d 句\n", v.Ja, kana, v.Zh, c[i])
	}
	var b strings.Builder
	promptTmpl.Execute(&b, map[string]any{
		"Part":  part,
		"Total": total,
		"Words": strings.TrimRight(w.String(), "\n"),
		"Known": strings.Join(known, "、"),
	})
	return b.String()
}

// ---------- 出过的 ----------

var nameRe = regexp.MustCompile(`^(\d{3})(?:_(\d+))?$`)

type output struct {
	Name string `json:"name"`
	Part int    `json:"part"`
	N    int    `json:"n"`
	Time string `json:"time"`
	PDF  bool   `json:"pdf"`
	mod  time.Time
}

func outDir() string { return filepath.Join(cfg.dir, "词句加量") }
func pdfDir() string { return filepath.Join(outDir(), "打印") }

func outputs() []output {
	ents, _ := os.ReadDir(outDir())
	var outs []output
	for _, e := range ents {
		name := strings.TrimSuffix(e.Name(), ".csv")
		m := nameRe.FindStringSubmatch(name)
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".csv") || m == nil {
			continue
		}
		part, _ := strconv.Atoi(m[1])
		fi, err := e.Info()
		if err != nil {
			continue
		}
		rows, _ := readCSV(filepath.Join(outDir(), e.Name()))
		_, perr := os.Stat(filepath.Join(pdfDir(), name+".pdf"))
		outs = append(outs, output{Name: name, Part: part, N: len(rows), Time: fi.ModTime().Format("01-02 15:04"), PDF: perr == nil, mod: fi.ModTime()})
	}
	sort.Slice(outs, func(i, j int) bool { return outs[i].mod.After(outs[j].mod) })
	return outs
}

// outName：这课下一个没用过的文件名（001、001_2、001_3…）。
func outName(part int) string {
	base := fmt.Sprintf("%03d", part)
	name := base
	for k := 2; ; k++ {
		if _, err := os.Stat(filepath.Join(outDir(), name+".csv")); errors.Is(err, os.ErrNotExist) {
			return name
		}
		name = fmt.Sprintf("%s_%d", base, k)
	}
}

// ---------- 接口 ----------

type lessonInfo struct {
	Part    int `json:"part"`
	Size    int `json:"size"`
	Targets int `json:"targets"`
	Done    int `json:"done"`
}

func apiLessons(w http.ResponseWriter, r *http.Request) {
	files, _ := filepath.Glob(filepath.Join(cfg.dir, "词句", "按份拆分", "[0-9][0-9][0-9].csv"))
	sort.Strings(files)
	kn, order := knownIDs(), wordOrder()
	outs := outputs()
	done := map[int]int{}
	for _, o := range outs {
		done[o.Part]++
	}
	var ls []lessonInfo
	next := 0
	for _, f := range files {
		part, _ := strconv.Atoi(strings.TrimSuffix(filepath.Base(f), ".csv"))
		t, k, err := lessonWords(part, kn, order)
		if err != nil {
			continue
		}
		ls = append(ls, lessonInfo{Part: part, Size: len(t) + len(k), Targets: len(t), Done: done[part]})
		if next == 0 && done[part] == 0 && len(t) > 0 {
			next = part
		}
	}
	writeJSON(w, map[string]any{"lessons": ls, "next": next, "outputs": outs})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}

type job struct {
	ID       int    `json:"id"`
	Part     int    `json:"part"`
	Count    int    `json:"count"`
	Words    int    `json:"words"`
	State    string `json:"state"` // running / done / warn / failed
	Stage    string `json:"stage"`
	Msg      string `json:"msg"`
	PDF      string `json:"pdf,omitempty"`
	Started  int64  `json:"started"`
	Finished int64  `json:"finished,omitempty"`
}

var (
	mu     sync.Mutex // 管 jobs 和每个 job 的字段
	jobs   []*job
	nextID = 1
	nameMu sync.Mutex // 管「挑文件名＋写 CSV」，同一课同时出两份不会撞名
)

func apiJobs(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	defer mu.Unlock()
	out := []job{}
	for i := len(jobs) - 1; i >= 0 && len(out) < 20; i-- {
		out = append(out, *jobs[i])
	}
	writeJSON(w, out)
}

func apiRun(w http.ResponseWriter, r *http.Request) {
	var req struct{ Part, Count int }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求看不懂", http.StatusBadRequest)
		return
	}
	if req.Count < 1 || req.Count > 300 {
		http.Error(w, "句数要在 1～300 之间", http.StatusBadRequest)
		return
	}
	t, k, err := lessonWords(req.Part, knownIDs(), wordOrder())
	if err != nil {
		http.Error(w, fmt.Sprintf("第 %d 课的词表读不了：%v", req.Part, err), http.StatusBadRequest)
		return
	}
	if len(t) == 0 {
		http.Error(w, fmt.Sprintf("第 %d 课的词在背单词里都标成完全会了，没有要练的", req.Part), http.StatusBadRequest)
		return
	}
	if req.Count < len(t) {
		http.Error(w, fmt.Sprintf("第 %d 课要练 %d 个词，句数至少要 %d", req.Part, len(t), len(t)), http.StatusBadRequest)
		return
	}
	mu.Lock()
	j := &job{ID: nextID, Part: req.Part, Count: req.Count, Words: len(t), State: "running", Stage: "出题中", Msg: "Gemini 在写", Started: time.Now().UnixMilli()}
	nextID++
	jobs = append(jobs, j)
	mu.Unlock()
	go run(j, t, k)
	writeJSON(w, j)
}

func servePDF(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !nameRe.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, filepath.Join(pdfDir(), name+".pdf"))
}

// ---------- 出题流程 ----------

func run(j *job, targets []vocab, known []string) {
	set := func(f func()) { mu.Lock(); f(); mu.Unlock() }
	fail := func(msg string) {
		set(func() { j.State, j.Stage, j.Msg, j.Finished = "failed", "失败", msg, time.Now().UnixMilli() })
		log.Printf("第 %d 课失败：%s", j.Part, msg)
	}
	log.Printf("第 %d 课开始：%d 个词、%d 句", j.Part, len(targets), j.Count)
	prompt := buildPrompt(j.Part, j.Count, targets, known)
	work := filepath.Join(cfg.data, "work", fmt.Sprintf("%s-%03d-%d", time.Now().Format("20060102-150405"), j.Part, j.ID))
	if err := os.MkdirAll(work, 0o755); err != nil {
		fail(err.Error())
		return
	}
	os.WriteFile(filepath.Join(work, "prompt.txt"), []byte(prompt), 0o644)

	var rows []row
	for try := 1; try <= 2; try++ {
		if try == 2 {
			set(func() { j.Msg = "第一回交的不像样，Gemini 在重写" })
		}
		gen := filepath.Join(work, fmt.Sprintf("try%d", try)) // agy 在空目录里跑
		os.MkdirAll(gen, 0o755)
		out, err := runAgy(gen, prompt)
		if err == nil {
			rows, err = parseOut(out)
			if err == nil && len(rows) < j.Count*9/10 {
				err = fmt.Errorf("只写了 %d 句（要 %d 句）", len(rows), j.Count)
			}
		}
		if err == nil {
			break
		}
		log.Printf("第 %d 课第 %d 回：%v", j.Part, try, err)
		if try == 2 {
			fail("Gemini 两回都没交好：" + err.Error() + "（原样输出在 " + work + "）")
			return
		}
	}

	set(func() { j.Stage, j.Msg = "排版中", fmt.Sprintf("写好了 %d 句，正在排版", len(rows)) })
	if err := os.MkdirAll(pdfDir(), 0o755); err != nil {
		fail(err.Error())
		return
	}
	nameMu.Lock()
	name := outName(j.Part)
	csvPath := filepath.Join(outDir(), name+".csv")
	err := writeCSV(csvPath, rows)
	nameMu.Unlock()
	if err != nil {
		fail("存 CSV 失败：" + err.Error())
		return
	}
	title := fmt.Sprintf("词句加量 · 第 %d 课", j.Part)
	if m := nameRe.FindStringSubmatch(name); m != nil && m[2] != "" {
		title += "（第 " + m[2] + " 版）"
	}
	pdfPath := filepath.Join(pdfDir(), name+".pdf")
	if err := makePDF(pageHTML(title, rows), pdfPath, work); err != nil {
		fail(err.Error() + "（CSV 已存）")
		return
	}
	pages := pdfPages(pdfPath)
	set(func() {
		j.PDF, j.Stage, j.Msg = name, "送打印机", fmt.Sprintf("%d 句%s，正在送打印机", len(rows), pages)
	})

	id, err := printPDF(pdfPath)
	if err != nil {
		set(func() {
			j.State, j.Stage, j.Finished = "warn", "没打出来", time.Now().UnixMilli()
			j.Msg = fmt.Sprintf("%d 句%s，PDF 存好了，送打印机失败：%v", len(rows), pages, err)
		})
		log.Printf("第 %d 课打印失败：%v", j.Part, err)
		return
	}
	os.MkdirAll(cfg.printed, 0o755)
	copyFile(csvPath, filepath.Join(cfg.printed, "词句加量_"+name+".csv"))
	set(func() {
		j.State, j.Stage, j.Finished = "done", "完成", time.Now().UnixMilli()
		j.Msg = fmt.Sprintf("%d 句%s，已送打印机（%s）", len(rows), pages, id)
	})
	log.Printf("第 %d 课完成：%s，%d 句，打印作业 %s", j.Part, name, len(rows), id)
}

func runAgy(dir, prompt string) (string, error) {
	cmd := exec.Command(cfg.agy, "-p", prompt, "--model", cfg.model, "--sandbox",
		"--output-format", "text", "--print-timeout", "40m")
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	os.WriteFile(filepath.Join(dir, "out.txt"), out.Bytes(), 0o644)
	os.WriteFile(filepath.Join(dir, "err.txt"), errb.Bytes(), 0o644)
	if err != nil {
		return "", fmt.Errorf("agy 出错：%v %s", err, lastLine(errb.String()))
	}
	return out.String(), nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

type row struct{ No, Zh, Ja, Word, Note string }

var fenceRe = regexp.MustCompile("(?m)^```.*$")

// parseOut：从 Gemini 交回来的文字里抠出 CSV（去掉代码块标记、表头前的废话），重新编句号。
func parseOut(s string) ([]row, error) {
	s = fenceRe.ReplaceAllString(strings.TrimPrefix(s, "\uFEFF"), "")
	lines := strings.Split(s, "\n")
	start := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "句号") {
			start = i
			break
		}
	}
	if start < 0 {
		return nil, errors.New("交回来的里面找不到表头「句号」")
	}
	r := csv.NewReader(strings.NewReader(strings.Join(lines[start+1:], "\n")))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	var rows []row
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(rec) < 4 || len(rec) > 5 {
			continue
		}
		x := row{Zh: strings.TrimSpace(rec[1]), Ja: strings.TrimSpace(rec[2]), Word: strings.TrimSpace(rec[3])}
		if len(rec) == 5 {
			x.Note = strings.TrimSpace(rec[4])
		}
		if x.Zh == "" || x.Ja == "" {
			continue
		}
		rows = append(rows, x)
	}
	for i := range rows {
		rows[i].No = strconv.Itoa(i + 1)
	}
	return rows, nil
}

func writeCSV(path string, rows []row) error {
	var b bytes.Buffer
	b.WriteString("\uFEFF")
	w := csv.NewWriter(&b)
	w.Write([]string{"句号", "中文", "日文", "词", "注"})
	for _, r := range rows {
		w.Write([]string{r.No, r.Zh, r.Ja, r.Word, r.Note})
	}
	w.Flush()
	return os.WriteFile(path, b.Bytes(), 0o644)
}

// pdfCSS：照搬 ~/.local/scripts/sentence-print.py，版式跟词句一样。
const pdfCSS = `
@page { size: A4; margin: 8.5mm 10mm 8.5mm 10mm; }
* { box-sizing: border-box; }
body { margin: 0; font-family: "Noto Sans CJK SC", sans-serif; font-size: 9.6pt; color: #111; }
.head { display: flex; justify-content: space-between; align-items: baseline;
        border-bottom: 1.2pt solid #222; padding-bottom: 1.2mm; margin-bottom: 1.5mm; }
.head .t { font-size: 12.5pt; font-weight: 700; letter-spacing: 0.5pt; }
.head .s { font-size: 8.5pt; color: #666; }
table { width: 100%; border-collapse: collapse; table-layout: fixed; }
col.n { width: 6.5mm; } col.zh { width: 36%; }
tr { break-inside: avoid; }
tr:nth-child(even) td { background: #f3f4f6; }
td { padding: 0.7mm 1.6mm; vertical-align: top; border-bottom: 0.4pt solid #d4d4d8; line-height: 1.38; }
td.n { color: #888; font-size: 7.5pt; text-align: right; padding-right: 1.2mm; padding-top: 1.3mm; }
td.jp { font-family: "Noto Sans CJK JP", sans-serif; border-left: 1.4pt solid #333; line-height: 1.38; padding-top: 0.7mm; }
b { font-weight: 700; }
.note { display: block; font-family: "Noto Sans CJK SC", sans-serif; font-size: 7.5pt; color: #777; line-height: 1.3; margin-top: 0.2mm; }
`

var bracketRe = regexp.MustCompile(`【(.+?)】`)

func mark(s string) string { return bracketRe.ReplaceAllString(html.EscapeString(s), "<b>$1</b>") }

func pageHTML(title string, rows []row) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><style>%s</style></head><body>`+
		`<div class="head"><span class="t">%s</span><span class="s">%d 句　　　日期 ________</span></div>`+
		`<table><colgroup><col class="n"><col class="zh"><col class="jp"></colgroup>`, pdfCSS, html.EscapeString(title), len(rows))
	for _, r := range rows {
		note := ""
		if r.Note != "" {
			note = `<span class="note">` + html.EscapeString(r.Note) + `</span>`
		}
		fmt.Fprintf(&b, `<tr><td class="n">%s</td><td class="zh">%s</td><td class="jp" lang="ja">%s%s</td></tr>`,
			r.No, mark(r.Zh), mark(r.Ja), note)
	}
	b.WriteString(`</table></body></html>`)
	return b.String()
}

func makePDF(page, pdfPath, work string) error {
	hp := filepath.Join(work, "page.html")
	if err := os.WriteFile(hp, []byte(page), 0o644); err != nil {
		return err
	}
	out, err := exec.Command("chromium", "--headless", "--disable-gpu", "--no-pdf-header-footer",
		"--user-data-dir="+filepath.Join(work, "chromium"), "--print-to-pdf="+pdfPath, "file://"+hp).CombinedOutput()
	if err != nil {
		return fmt.Errorf("chromium 出 PDF 失败：%v %s", err, lastLine(string(out)))
	}
	if fi, err := os.Stat(pdfPath); err != nil || fi.Size() == 0 {
		return errors.New("PDF 没出来")
	}
	return nil
}

func pdfPages(pdf string) string {
	out, err := exec.Command("pdfinfo", pdf).Output()
	if err != nil {
		return ""
	}
	if m := regexp.MustCompile(`Pages:\s+(\d+)`).FindSubmatch(out); m != nil {
		return "、" + string(m[1]) + " 页"
	}
	return ""
}

var lpIDRe = regexp.MustCompile(`request id is (\S+)`)

func printPDF(pdf string) (string, error) {
	out, err := exec.Command("lp", "-d", cfg.printer, pdf).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v %s", err, strings.TrimSpace(string(out)))
	}
	if m := lpIDRe.FindStringSubmatch(string(out)); m != nil {
		return m[1], nil
	}
	return strings.TrimSpace(string(out)), nil
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}
