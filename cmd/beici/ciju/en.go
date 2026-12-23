package ciju

import (
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"
)

//go:embed prompt_en.txt
var promptEnText string

var promptEnTmpl = template.Must(template.New("prompt_en").Parse(promptEnText))

// HelpEn：英语那份「写句子」的说明，拼进 beici -h。
const HelpEn = `写句子（英语那份首页下面那一块）：
  跟着背的词走：过新词时攒够 20 个不会的、一起考两轮的那些就是一批，勾哪一批就给那批的词出中译英句子。
  1. 让 Gemini（agy 命令行，模型同上）照 ciju/prompt_en.txt 写，一个词四句：步 1、2、3 是同一句话越接越长
     （新接的那截写在〔〕里，印成下划线），「混」换个场景，打散放在最后；
  2. 逐词核一遍格式（四步齐不齐、括号配不配对、后一步是不是在前一步上直接接的），不合格的词单独再要一回，
     还不行的不印、在页面上说一声；一批里不行的超过一成就算失败。英文写得对不对不经过人工检查；
  3. 存成 英语/词句/NNN.csv（NNN＝第几批；同一批再出一次存 NNN_2.csv，不盖旧的），排成 A4 存 英语/词句/打印/NNN.pdf；
     「出题并打印」还送打印机，送出去以后往 ~/temp/打印过的/ 存一份 英语词句_NNN.csv。
  出题的原始材料在 ~/.local/share/beici-en/work/。20 个词 80 句大约 10 分钟。
`

type enRow struct{ Step, Zh, En, Word, Note string }

type enWord struct{ ID, En, Zh string }

// enBatch：背单词时一起攒、一起考的一批词。
type enBatch struct {
	No    int
	Day   string // 哪天攒的（最晚那个词的日子）
	Words []enWord
}

// RegisterEn：把英语那份的「写句子」挂到背单词的 mux 上。接口路径跟日语的词句加量一样，页面共用。
func RegisterEn(mux *http.ServeMux, c Config) {
	cfg = c
	cfg.Out = filepath.Join(cfg.Dir, "词句")
	for _, b := range []string{cfg.Agy, "chromium", "lp", "pdfinfo"} {
		if _, err := exec.LookPath(b); err != nil {
			log.Printf("写句子：找不到 %s（%v），出题会失败", b, err)
		}
	}
	if err := os.MkdirAll(cfg.Data, 0o755); err != nil {
		log.Printf("写句子：建不了工作目录：%v", err)
	}
	mux.HandleFunc("GET /api/ciju/lessons", apiLessonsEn)
	mux.HandleFunc("GET /api/ciju/jobs", apiJobs)
	mux.HandleFunc("POST /api/ciju/run", apiRunEn)
	mux.HandleFunc("GET /ciju/pdf/{name}", servePDF)
}

// enBatches：背单词进度里考过两轮的每一批，按第几批排。没有进度就是空的。
func enBatches() ([]enBatch, error) {
	b, err := os.ReadFile(cfg.Beici)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st struct {
		Words map[string]struct {
			First string `json:"first"`
			Batch int    `json:"batch"`
		} `json:"words"`
		Sealed int `json:"sealed"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("背单词的进度读不懂：%v", err)
	}
	files, _ := filepath.Glob(filepath.Join(cfg.Dir, "词句", "按份拆分", "*.csv")) // 连 生词插队.csv（攒来的词）一起，跟背单词读的一样
	sort.Strings(files)
	by := map[int]*enBatch{}
	for _, f := range files {
		if strings.ContainsAny(filepath.Base(f)[:1], "._") {
			continue
		}
		rows, err := readCSV(f)
		if err != nil {
			continue
		}
		for _, r := range rows {
			w, ok := st.Words[r["序号"]]
			if !ok || w.Batch == 0 || w.Batch > st.Sealed || r["英文"] == "" {
				continue
			}
			x := by[w.Batch]
			if x == nil {
				x = &enBatch{No: w.Batch}
				by[w.Batch] = x
			}
			x.Day = max(x.Day, w.First)
			x.Words = append(x.Words, enWord{r["序号"], r["英文"], r["中文"]})
		}
	}
	out := make([]enBatch, 0, len(by))
	for _, x := range by {
		out = append(out, *x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].No < out[j].No })
	return out, nil
}

type enLesson struct {
	lessonInfo
	Day   string   `json:"day"`   // 12-22
	Words []string `json:"words"` // 这一批是哪些词
}

func apiLessonsEn(w http.ResponseWriter, r *http.Request) {
	bs, err := enBatches()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	outs := outputs()
	done := map[int]int{}
	for _, o := range outs {
		done[o.Part]++
	}
	busy := map[int]bool{} // 正在出的不算没出过
	mu.Lock()
	for _, j := range jobs {
		busy[j.Part] = busy[j.Part] || j.State == "running"
	}
	mu.Unlock()
	ls := []enLesson{}
	next := 0
	for _, b := range bs {
		l := enLesson{lessonInfo{Part: b.No, Size: len(b.Words), Targets: len(b.Words), Done: done[b.No]}, shortDay(b.Day), nil}
		for _, x := range b.Words {
			l.Words = append(l.Words, x.En)
		}
		ls = append(ls, l)
		if l.Done == 0 && !busy[b.No] {
			next = b.No // 刚背的那批，没出过就勾它
		}
	}
	if outs == nil {
		outs = []output{}
	}
	writeJSON(w, map[string]any{"lessons": ls, "next": next, "outputs": outs})
}

func shortDay(d string) string {
	if len(d) == len("2006-01-02") {
		return d[5:]
	}
	return d
}

func apiRunEn(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Parts []int `json:"parts"`
		Print bool  `json:"print"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求看不懂", http.StatusBadRequest)
		return
	}
	if len(req.Parts) == 0 {
		http.Error(w, "先勾一批", http.StatusBadRequest)
		return
	}
	if len(req.Parts) > 10 {
		http.Error(w, "一次最多勾 10 批", http.StatusBadRequest)
		return
	}
	bs, err := enBatches()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	by := map[int]enBatch{}
	for _, b := range bs {
		by[b.No] = b
	}
	var plans []enBatch
	seen := map[int]bool{}
	for _, no := range req.Parts {
		if seen[no] {
			continue
		}
		seen[no] = true
		b, ok := by[no]
		if !ok {
			http.Error(w, fmt.Sprintf("没有第 %d 批（攒够了、考过两轮才算一批）", no), http.StatusBadRequest)
			return
		}
		plans = append(plans, b)
	}
	var started []job
	for _, b := range plans {
		mu.Lock()
		j := &job{ID: nextID, Part: b.No, Count: 4 * len(b.Words), Words: len(b.Words), Print: req.Print,
			State: "running", Stage: "出题中", Msg: "Gemini 在写", Started: time.Now().UnixMilli()}
		nextID++
		jobs = append(jobs, j)
		started = append(started, *j)
		mu.Unlock()
		go runEn(j, b)
	}
	writeJSON(w, started)
}

func runEn(j *job, b enBatch) {
	set := func(f func()) { mu.Lock(); f(); mu.Unlock() }
	fail := func(msg string) {
		set(func() { j.State, j.Stage, j.Msg, j.Finished = "failed", "失败", msg, time.Now().UnixMilli() })
		log.Printf("写句子第 %d 批失败：%s", j.Part, msg)
	}
	log.Printf("写句子第 %d 批开始：%d 个词、打印=%v", b.No, len(b.Words), j.Print)
	work := filepath.Join(cfg.Data, fmt.Sprintf("%s-%03d-%d", time.Now().Format("20060102-150405"), b.No, j.ID))
	got := map[string][]enRow{} // 序号 → 四句
	left := b.Words
	for try := 1; try <= 2 && len(left) > 0; try++ {
		if try == 2 {
			set(func() { j.Msg = fmt.Sprintf("%d 个词写得不合格，Gemini 在重写", len(left)) })
		}
		gen := filepath.Join(work, fmt.Sprintf("try%d", try)) // agy 在空目录里跑
		if err := os.MkdirAll(gen, 0o755); err != nil {
			fail(err.Error())
			return
		}
		prompt := enPrompt(left)
		os.WriteFile(filepath.Join(work, fmt.Sprintf("prompt%d.txt", try)), []byte(prompt), 0o644)
		out, err := runAgy(gen, prompt)
		if err != nil {
			log.Printf("写句子第 %d 批第 %d 回：%v", b.No, try, err)
			if try == 2 && len(got) == 0 {
				fail("Gemini 两回都没交：" + err.Error() + "（材料在 " + work + "）")
				return
			}
			continue
		}
		ok, why := parseEn(out, left)
		for id, rows := range ok {
			got[id] = rows
		}
		var bad []enWord
		for _, x := range left {
			if got[x.ID] == nil {
				bad = append(bad, x)
				log.Printf("写句子第 %d 批第 %d 回：%s 不合格：%s", b.No, try, x.En, why[x.ID])
			}
		}
		left = bad
	}
	if len(left)*10 > len(b.Words) {
		fail(fmt.Sprintf("%d 个词里有 %d 个没写好（材料在 %s）", len(b.Words), len(left), work))
		return
	}
	missing := ""
	if len(left) > 0 {
		var ws []string
		for _, x := range left {
			ws = append(ws, x.En)
		}
		missing = "；" + strings.Join(ws, "、") + " 没写好，没放进去"
	}
	rows := enOrder(b, got)

	set(func() { j.Stage, j.Msg = "排版中", fmt.Sprintf("写好了 %d 句，正在排版", len(rows)) })
	if err := os.MkdirAll(pdfDir(), 0o755); err != nil {
		fail(err.Error())
		return
	}
	nameMu.Lock()
	name := outName(b.No)
	csvPath := filepath.Join(outDir(), name+".csv")
	err := writeEnCSV(csvPath, rows)
	nameMu.Unlock()
	if err != nil {
		fail("存 CSV 失败：" + err.Error())
		return
	}
	title := fmt.Sprintf("英语词句 · 第 %d 批", b.No)
	if m := nameRe.FindStringSubmatch(name); m != nil && m[2] != "" {
		title += "（第 " + m[2] + " 版）"
	}
	pdf := filepath.Join(pdfDir(), name+".pdf")
	if err := fitPDF(enPage(title, shortDay(b.Day), len(b.Words), rows), pdf, work); err != nil {
		fail(err.Error() + "（CSV 已存）")
		return
	}
	pages := pdfPages(pdf)
	if !j.Print {
		set(func() {
			j.PDF, j.State, j.Stage, j.Finished = name, "done", "出好了", time.Now().UnixMilli()
			j.Msg = fmt.Sprintf("%d 句%s，PDF 存好了（没打印）%s", len(rows), pages, missing)
		})
		log.Printf("写句子第 %d 批出好了：%s，%d 句（没打印）", b.No, name, len(rows))
		return
	}
	set(func() {
		j.PDF, j.Stage, j.Msg = name, "送打印机", fmt.Sprintf("%d 句%s，正在送打印机", len(rows), pages)
	})
	id, err := printPDF(pdf)
	if err != nil {
		set(func() {
			j.State, j.Stage, j.Finished = "warn", "没打出来", time.Now().UnixMilli()
			j.Msg = fmt.Sprintf("%d 句%s，PDF 存好了，送打印机失败：%v%s", len(rows), pages, err, missing)
		})
		log.Printf("写句子第 %d 批打印失败：%v", b.No, err)
		return
	}
	os.MkdirAll(cfg.Printed, 0o755)
	copyFile(csvPath, filepath.Join(cfg.Printed, "英语词句_"+name+".csv"))
	set(func() {
		j.State, j.Stage, j.Finished = "done", "完成", time.Now().UnixMilli()
		j.Msg = fmt.Sprintf("%d 句%s，已送打印机（%s）%s", len(rows), pages, id, missing)
	})
	log.Printf("写句子第 %d 批完成：%s，%d 句，打印作业 %s", b.No, name, len(rows), id)
}

// ---------- 出题、核格式 ----------

func enPrompt(words []enWord) string {
	var w strings.Builder
	for _, x := range words {
		fmt.Fprintf(&w, "- %s：%s\n", x.En, x.Zh)
	}
	var b strings.Builder
	promptEnTmpl.Execute(&b, map[string]any{
		"N":     len(words),
		"Total": 4 * len(words),
		"Words": strings.TrimRight(w.String(), "\n"),
	})
	return b.String()
}

var enSteps = []string{"1", "2", "3", "混"}

// 英文里混进来的全角标点、弯引号换成半角的。
var halfWidth = strings.NewReplacer("，", ", ", "。", ".", "？", "?", "！", "!", "：", ": ", "；", "; ", "’", "'", "‘", "'", "“", `"`, "”", `"`)

// parseEn：从 Gemini 交回来的里面按词收四句。合格的进 ok（步 1、2、3、混 的顺序），不合格的在 why 里说为什么。
func parseEn(out string, words []enWord) (ok map[string][]enRow, why map[string]string) {
	id := map[string]string{}
	for _, w := range words {
		id[strings.ToLower(w.En)] = w.ID
	}
	by := map[string]map[string]enRow{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(line), "|")
		if len(f) < 4 {
			continue
		}
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		k, known := id[strings.ToLower(f[0])]
		if !known {
			continue
		}
		r := enRow{Step: strings.TrimPrefix(f[1], "步"), Zh: f[2], En: strings.Join(strings.Fields(halfWidth.Replace(f[3])), " "), Word: f[0]}
		r.Step = strings.TrimSpace(r.Step)
		if len(f) > 4 {
			r.Note = f[4]
		}
		if by[k] == nil {
			by[k] = map[string]enRow{}
		}
		if _, dup := by[k][r.Step]; !dup {
			by[k][r.Step] = r
		}
	}
	ok, why = map[string][]enRow{}, map[string]string{}
	for _, w := range words {
		rows := []enRow{}
		for _, s := range enSteps {
			if r, has := by[w.ID][s]; has {
				r.Word = w.En
				rows = append(rows, r)
			}
		}
		if msg := checkEn(w, rows); msg != "" {
			why[w.ID] = msg
			continue
		}
		ok[w.ID] = rows
	}
	return ok, why
}

var (
	targetRe = regexp.MustCompile(`【([^【】〔〕]+)】`)
	addedRe  = regexp.MustCompile(`〔([^〔〕]+)〕`)
	tokenRe  = regexp.MustCompile(`[A-Za-z0-9]+(?:['-][A-Za-z0-9]+)*`)
)

func pairs(s string, re *regexp.Regexp, open, shut string) int {
	n := len(re.FindAllString(s, -1))
	if strings.Count(s, open) != n || strings.Count(s, shut) != n {
		return -1 // 不配对
	}
	return n
}

func enTokens(s string) []string {
	return tokenRe.FindAllString(strings.ToLower(strings.NewReplacer("【", "", "】", "", "〔", "", "〕", "").Replace(s)), -1)
}

// checkEn：一个词的四句格式对不对；对就返回空的。
func checkEn(w enWord, rows []enRow) string {
	if len(rows) != len(enSteps) {
		return fmt.Sprintf("只有 %d 句", len(rows))
	}
	for _, r := range rows {
		at := "步 " + r.Step + " "
		if pairs(r.En, targetRe, "【", "】") != 1 || pairs(r.Zh, targetRe, "【", "】") < 1 {
			return at + "【】不对"
		}
		za, ea := pairs(r.Zh, addedRe, "〔", "〕"), pairs(r.En, addedRe, "〔", "〕")
		if grows := r.Step == "2" || r.Step == "3"; grows && (za < 1 || ea < 1) || !grows && (za != 0 || ea != 0) {
			return at + "〔〕不对"
		}
		t := enTokens(targetRe.FindStringSubmatch(r.En)[1])
		if len(t) == 0 || t[0][0] != strings.ToLower(w.En)[0] {
			return at + "【】里不是这个词"
		}
	}
	for i := 1; i <= 2; i++ {
		a, b := enTokens(rows[i-1].En), enTokens(rows[i].En)
		k := 0
		for _, x := range b {
			if k < len(a) && x == a[k] {
				k++
			}
		}
		if k < len(a) || len(b) <= len(a) {
			return "步 " + rows[i].Step + " 不是在上一步后面直接接的"
		}
	}
	return ""
}

// enOrder：先按词排三步，最后把「混」打散放一块；一个词的「混」离它自己那三步尽量远。同一批每次排出来一样。
func enOrder(b enBatch, got map[string][]enRow) []enRow {
	var rows, mix []enRow
	for _, w := range b.Words {
		if g := got[w.ID]; g != nil {
			rows = append(rows, g[:3]...)
			mix = append(mix, g[3])
		}
	}
	rnd := rand.New(rand.NewSource(int64(b.No)))
	best, bestMin := []int(nil), -1
	for t := 0; t < 400 && len(mix) > 0; t++ {
		p := rnd.Perm(len(mix)) // p[i]＝第 i 个位置放第几个词的
		mn := 1 << 30
		for i, k := range p {
			mn = min(mn, len(mix)-k+i)
		}
		if mn > bestMin {
			best, bestMin = p, mn
		}
	}
	for _, k := range best {
		rows = append(rows, mix[k])
	}
	return rows
}

func writeEnCSV(path string, rows []enRow) error {
	var b strings.Builder
	b.WriteString("\uFEFF")
	w := csv.NewWriter(&b)
	w.Write([]string{"句号", "步", "中文", "英文", "词", "注"})
	for i, r := range rows {
		w.Write([]string{strconv.Itoa(i + 1), r.Step, r.Zh, r.En, r.Word, r.Note})
	}
	w.Flush()
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

// ---------- 排版 ----------

const enCSS = `
@page { size: A4; margin: 9mm 10mm; }
* { box-sizing: border-box; }
body { margin: 0; font-family: "Noto Sans CJK SC", sans-serif; font-size: 10pt; color: #111; }
.head { display: flex; justify-content: space-between; align-items: baseline;
        border-bottom: 1.2pt solid #222; padding-bottom: 1.2mm; margin-bottom: 2mm; }
.head .t { font-size: 13pt; font-weight: 700; letter-spacing: 0.5pt; }
.head .s { font-size: 8.5pt; color: #666; }
table { width: 100%; border-collapse: collapse; table-layout: fixed; }
col.n { width: 7mm; } col.zh { width: 42%; }
tbody.g { break-inside: avoid; border-top: 0.9pt solid #777; }
tbody.g.odd td { background: #f4f5f7; }
td { padding: 0.75mm 1.6mm; vertical-align: top; line-height: 1.42; }
tr + tr td { border-top: 0.3pt dashed #c4c4cc; }
td.n { color: #888; font-size: 7.5pt; text-align: right; padding-right: 1.2mm; padding-top: 1.4mm; }
tr.s2 td.zh { padding-left: 4.5mm; } tr.s3 td.zh { padding-left: 7.4mm; }
td.en { font-family: "Ubuntu Sans", "Noto Sans", "Noto Sans CJK SC", sans-serif; border-left: 1.4pt solid #333; font-size: 10.4pt; }
b { font-weight: 700; }
u { text-decoration: none; border-bottom: 0.8pt solid #222; }
.note { display: block; font-family: "Noto Sans CJK SC", sans-serif; font-size: 7.6pt; color: #777; line-height: 1.35; }
.mixh { break-after: avoid; }
.mixh td { font-weight: 700; padding: 2.4mm 1.6mm 1mm; background: none; }
`

// fitPDF：最后一页常常只剩一两句。字缩到九成以内能省下一页就缩，省不下就按原大小。
func fitPDF(page, pdf, work string) error {
	if err := makePDF(page, pdf, work); err != nil {
		return err
	}
	full := pageCount(pdf)
	if full < 2 {
		return nil
	}
	for _, z := range []string{".97", ".94", ".91"} {
		if err := makePDF(strings.Replace(page, "<body>", `<body style="zoom:`+z+`">`, 1), pdf, work); err != nil {
			return err
		}
		if n := pageCount(pdf); n > 0 && n < full {
			return nil
		}
	}
	return makePDF(page, pdf, work)
}

// markEn：【目标词】加粗，〔新接上去的那截〕下划线。
func markEn(s string) string { return addedRe.ReplaceAllString(mark(s), "<u>$1</u>") }

func enPage(title, day string, words int, rows []enRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><style>%s</style></head><body>`+
		`<div class="head"><span class="t">%s</span><span class="s">%s 背的 %d 个词，%d 句</span></div>`,
		enCSS, html.EscapeString(title), html.EscapeString(day), words, len(rows))
	b.WriteString(`<table><colgroup><col class="n"><col class="zh"><col class="en"></colgroup>`)
	open, group, last := false, 0, ""
	for i, r := range rows {
		key := r.Word
		if r.Step == "混" {
			key = "混" + strconv.Itoa(i) // 混着来的一句一组
			if !strings.HasPrefix(last, "混") {
				if open {
					b.WriteString(`</tbody>`)
				}
				b.WriteString(`<tbody class="mixh"><tr><td colspan="3">换个场景，打散了再来一遍</td></tr></tbody>`)
				open = false
			}
		}
		if key != last {
			if open {
				b.WriteString(`</tbody>`)
			}
			group++
			cls := "g"
			if group%2 == 1 {
				cls = "g odd"
			}
			fmt.Fprintf(&b, `<tbody class="%s">`, cls)
			open, last = true, key
		}
		note := ""
		if r.Note != "" {
			note = `<span class="note">` + html.EscapeString(r.Note) + `</span>`
		}
		step := map[string]string{"2": "s2", "3": "s3"}[r.Step]
		fmt.Fprintf(&b, `<tr class="%s"><td class="n">%d</td><td class="zh">%s</td><td class="en" lang="en">%s%s</td></tr>`,
			step, i+1, markEn(r.Zh), markEn(r.En), note)
	}
	if open {
		b.WriteString(`</tbody>`)
	}
	b.WriteString(`</table></body></html>`)
	return b.String()
}
