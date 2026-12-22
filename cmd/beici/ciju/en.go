package ciju

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// HelpEn：英语那份「写句子」的说明，拼进 beici -h。
const HelpEn = `写句子（英语那份首页下面那一块）：
  句子是事先写好的，在 英语/词句/NNN.csv（句号,步,中文,英文,词,注），这里不现出题，只做三件事：
  1. 把背单词里标了「完全会」的词的句子去掉；
  2. 排成 A4 PDF（左中文、右英文）存进 英语/词句/打印/NNN.pdf，同名 .csv 是这一版印了哪些句子、几号是哪句；
  3. 点「出并打印」就送打印机，送出去以后往 ~/temp/打印过的/ 存一份 英语词句_NNN.csv。
  一个词四句：步 1、2、3 是同一句话越接越长（新接的那截写在〔〕里，印成下划线），「混」是换个场景，打散放在最后。
  每课顶上那一框（今天往上接什么）读 英语/词句/接法.csv。再出一次会盖掉上回的 PDF。
`

type enRow struct{ Step, Zh, En, Word, Note string }

func enDir() string    { return filepath.Join(cfg.Dir, "词句") }
func enPDFDir() string { return filepath.Join(enDir(), "打印") }

// RegisterEn：把英语那份的「写句子」挂到背单词的 mux 上。接口路径跟日语的词句加量一样，页面共用。
func RegisterEn(mux *http.ServeMux, c Config) {
	cfg = c
	for _, b := range []string{"chromium", "lp", "pdfinfo"} {
		if _, err := exec.LookPath(b); err != nil {
			log.Printf("写句子：找不到 %s（%v），出 PDF 会失败", b, err)
		}
	}
	if err := os.MkdirAll(cfg.Data, 0o755); err != nil {
		log.Printf("写句子：建不了工作目录：%v", err)
	}
	mux.HandleFunc("GET /api/ciju/lessons", apiLessonsEn)
	mux.HandleFunc("GET /api/ciju/jobs", apiJobs)
	mux.HandleFunc("POST /api/ciju/run", apiRunEn)
	mux.HandleFunc("GET /ciju/pdf/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !nameRe.MatchString(name) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache") // 再出一次是盖掉原来的，别让浏览器拿旧的
		http.ServeFile(w, r, filepath.Join(enPDFDir(), name+".pdf"))
	})
}

// enPick：这课要写的句子——去掉「完全会」的词；words 是还要练几个词，size 是这课一共几个词。
// 句子还没写到这课时 rows 是空的。
func enPick(part int, kn map[string]bool) (rows []enRow, words, size int, err error) {
	cards, err := readCSV(lessonPath(part))
	if err != nil {
		return nil, 0, 0, err
	}
	skip := map[string]bool{}
	for _, c := range cards {
		if c["英文"] == "" {
			continue
		}
		size++
		if kn[c["序号"]] {
			skip[c["英文"]] = true
		} else {
			words++
		}
	}
	recs, err := readCSV(filepath.Join(enDir(), fmt.Sprintf("%03d.csv", part)))
	if os.IsNotExist(err) {
		return nil, words, size, nil
	}
	if err != nil {
		return nil, words, size, err
	}
	for _, r := range recs {
		if r["英文"] == "" || skip[r["词"]] {
			continue
		}
		rows = append(rows, enRow{Step: r["步"], Zh: r["中文"], En: r["英文"], Word: r["词"], Note: r["注"]})
	}
	return rows, words, size, nil
}

type enLesson struct {
	lessonInfo
	Sents int `json:"sents"` // 去掉完全会的，还有几句；0＝句子还没写到这课，或者全会了
}

func apiLessonsEn(w http.ResponseWriter, r *http.Request) {
	files, _ := filepath.Glob(filepath.Join(enDir(), "按份拆分", "[0-9][0-9][0-9].csv"))
	sort.Strings(files)
	kn := knownIDs()
	ls := []enLesson{}
	next := 0
	for _, f := range files {
		part, _ := strconv.Atoi(strings.TrimSuffix(filepath.Base(f), ".csv"))
		rows, words, size, err := enPick(part, kn)
		if err != nil {
			continue
		}
		done := 0
		if _, err := os.Stat(filepath.Join(enPDFDir(), fmt.Sprintf("%03d.pdf", part))); err == nil {
			done = 1
		}
		l := enLesson{lessonInfo{Part: part, Size: size, Targets: words, Done: done}, len(rows)}
		ls = append(ls, l)
		if next == 0 && done == 0 && len(rows) > 0 {
			next = part
		}
	}
	writeJSON(w, map[string]any{"lessons": ls, "next": next, "outputs": outputsEn()})
}

func outputsEn() []output {
	pdfs, _ := filepath.Glob(filepath.Join(enPDFDir(), "[0-9][0-9][0-9].pdf"))
	outs := []output{}
	for _, p := range pdfs {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(p), ".pdf")
		part, _ := strconv.Atoi(name)
		rows, _ := readCSV(strings.TrimSuffix(p, ".pdf") + ".csv")
		outs = append(outs, output{Name: name, Part: part, N: len(rows), Time: fi.ModTime().Format("01-02 15:04"), PDF: true, mod: fi.ModTime()})
	}
	sort.Slice(outs, func(i, j int) bool { return outs[i].mod.After(outs[j].mod) })
	return outs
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
		http.Error(w, "先勾一课", http.StatusBadRequest)
		return
	}
	if len(req.Parts) > 10 {
		http.Error(w, "一次最多勾 10 课", http.StatusBadRequest)
		return
	}
	type plan struct {
		part, words int
		rows        []enRow
	}
	kn := knownIDs()
	var plans []plan
	seen := map[int]bool{}
	for _, part := range req.Parts {
		if seen[part] {
			continue
		}
		seen[part] = true
		rows, words, _, err := enPick(part, kn)
		if err != nil {
			http.Error(w, fmt.Sprintf("第 %d 课读不了：%v", part, err), http.StatusBadRequest)
			return
		}
		if words == 0 {
			http.Error(w, fmt.Sprintf("第 %d 课的词都标成完全会了，没有要写的", part), http.StatusBadRequest)
			return
		}
		if len(rows) == 0 {
			http.Error(w, fmt.Sprintf("第 %d 课的句子还没写到", part), http.StatusBadRequest)
			return
		}
		plans = append(plans, plan{part, words, rows})
	}
	var started []job
	for _, p := range plans {
		mu.Lock()
		j := &job{ID: nextID, Part: p.part, Count: len(p.rows), Words: p.words, Print: req.Print,
			State: "running", Stage: "排版中", Started: time.Now().UnixMilli()}
		nextID++
		jobs = append(jobs, j)
		started = append(started, *j)
		mu.Unlock()
		go runEn(j, p.rows)
	}
	writeJSON(w, started)
}

func runEn(j *job, rows []enRow) {
	set := func(f func()) { mu.Lock(); f(); mu.Unlock() }
	fail := func(msg string) {
		set(func() { j.State, j.Stage, j.Msg, j.Finished = "failed", "失败", msg, time.Now().UnixMilli() })
		log.Printf("写句子第 %d 课失败：%s", j.Part, msg)
	}
	work := filepath.Join(cfg.Data, fmt.Sprintf("%s-%03d-%d", time.Now().Format("20060102-150405"), j.Part, j.ID))
	for _, d := range []string{work, enPDFDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			fail(err.Error())
			return
		}
	}
	defer os.RemoveAll(work) // 只有一页 HTML 和 chromium 的临时目录
	name := fmt.Sprintf("%03d", j.Part)
	pdf := filepath.Join(enPDFDir(), name+".pdf")
	if err := makePDF(enPage(j.Part, enHow(j.Part), rows), pdf, work); err != nil {
		fail(err.Error())
		return
	}
	snap := filepath.Join(enPDFDir(), name+".csv")
	if err := writeEnCSV(snap, rows); err != nil {
		fail("存 CSV 失败：" + err.Error())
		return
	}
	pages := pdfPages(pdf)
	if !j.Print {
		set(func() {
			j.PDF, j.State, j.Stage, j.Finished = name, "done", "出好了", time.Now().UnixMilli()
			j.Msg = fmt.Sprintf("%d 个词、%d 句%s（没打印）", j.Words, len(rows), pages)
		})
		return
	}
	set(func() { j.PDF, j.Stage, j.Msg = name, "送打印机", fmt.Sprintf("%d 句%s", len(rows), pages) })
	id, err := printPDF(pdf)
	if err != nil {
		set(func() {
			j.State, j.Stage, j.Finished = "warn", "没打出来", time.Now().UnixMilli()
			j.Msg = fmt.Sprintf("%d 句%s，PDF 存好了，送打印机失败：%v", len(rows), pages, err)
		})
		log.Printf("写句子第 %d 课打印失败：%v", j.Part, err)
		return
	}
	os.MkdirAll(cfg.Printed, 0o755)
	copyFile(snap, filepath.Join(cfg.Printed, "英语词句_"+name+".csv"))
	set(func() {
		j.State, j.Stage, j.Finished = "done", "完成", time.Now().UnixMilli()
		j.Msg = fmt.Sprintf("%d 个词、%d 句%s，已送打印机（%s）", j.Words, len(rows), pages, id)
	})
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

type how struct{ Name, Line, Zh, En string }

func enHow(part int) *how {
	recs, err := readCSV(filepath.Join(enDir(), "接法.csv"))
	if err != nil {
		return nil
	}
	for _, r := range recs {
		if r["份"] == strconv.Itoa(part) {
			return &how{r["接法"], r["一句话"], r["例句中文"], r["例句英文"]}
		}
	}
	return nil
}

const enCSS = `
@page { size: A4; margin: 9mm 10mm; }
* { box-sizing: border-box; }
body { margin: 0; font-family: "Noto Sans CJK SC", sans-serif; font-size: 10pt; color: #111; }
.head { display: flex; justify-content: space-between; align-items: baseline;
        border-bottom: 1.2pt solid #222; padding-bottom: 1.2mm; margin-bottom: 2mm; }
.head .t { font-size: 13pt; font-weight: 700; letter-spacing: 0.5pt; }
.head .s { font-size: 8.5pt; color: #666; }
.how { border: 0.9pt solid #333; border-radius: 1.8mm; padding: 1.6mm 3mm 1.8mm; margin-bottom: 2.4mm; line-height: 1.55; }
.how .n { font-weight: 700; font-size: 11pt; }
.how .l { color: #333; }
.how .en { font-weight: 700; margin-left: 3mm; }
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

var addRe = regexp.MustCompile(`〔(.+?)〕`)

// markEn：【目标词】加粗，〔新接上去的那截〕下划线。
func markEn(s string) string { return addRe.ReplaceAllString(mark(s), "<u>$1</u>") }

func enPage(part int, h *how, rows []enRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><style>%s</style></head><body>`+
		`<div class="head"><span class="t">英语词句 · 第 %d 课</span><span class="s">%d 句　　　日期 ________</span></div>`, enCSS, part, len(rows))
	if h != nil {
		e := html.EscapeString
		fmt.Fprintf(&b, `<div class="how"><div><span class="n">今天往上接：%s</span></div><div class="l">%s</div><div>%s<span class="en">%s</span></div></div>`,
			e(h.Name), e(h.Line), e(h.Zh), e(h.En))
	}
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
