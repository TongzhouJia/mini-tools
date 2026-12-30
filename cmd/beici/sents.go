package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 句子：词句/NNN.csv 一课一份，课号跟词的一样。一张卡一句，中文、日文一上来就都摆着，一句一句往下过。
// 不考、不排复习，只记每课过到第几句。

const sentsHelp = `句子（只有日语那份有）：
  首页「句子」那块：填第几课，点一下就从上回停的地方接着过。一张卡一句，中文、日文一上来就都摆着，念一遍；
  要练的词标成红字。空格＝没看懂（这一轮里隔几张再来一次，最多两次），回车＝看懂了、下一句。Z 撤回上一句，Esc 回首页。
  R：再念一遍，顺手把中文和日文放进剪贴板，摆在一行。点日文不念，好拿鼠标选字去查。
  句子在 -dir 的上一层（日语/词句/NNN.csv，表头 句号、中文、日文、词、注），只读不写。
  过到第几句记在 -data 的 句子.json；每按一下也往 记录/日期.csv 记一行，「哪一步」写「句子」。
`

type sent struct {
	No   int    `json:"no"`
	Zh   string `json:"zh"` // 【】里的是这句要练的词
	Ja   string `json:"ja"`
	Note string `json:"note,omitempty"`
	Say  string `json:"say"`
}

func plain(s string) string { return strings.NewReplacer("【", "", "】", "").Replace(s) }

// sents：过到哪了。
type sents struct {
	s    *server
	dir  string
	path string

	mu   sync.Mutex
	d    sentsData
	warm map[int]bool // 读音已经在合的课
}

type sentsData struct {
	Part int         `json:"part"` // 上回过的是第几课
	At   map[int]int `json:"at"`   // 每课过了几句；跟总数一样就是过完了
}

func newSents(s *server) (*sents, error) {
	q := &sents{s: s, dir: filepath.Dir(s.dir), path: filepath.Join(s.data, "句子.json"), warm: map[int]bool{}}
	b, err := os.ReadFile(q.path)
	if err == nil {
		err = json.Unmarshal(b, &q.d)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s 读不懂（%v），先别动它，找我看看", q.path, err)
	}
	if q.d.At == nil {
		q.d.At = map[int]int{}
	}
	return q, nil
}

var sentFile = regexp.MustCompile(`^(\d{3})\.csv$`)

// parts：有句子的课，从小到大。
func (q *sents) parts() []int {
	ents, _ := os.ReadDir(q.dir)
	var out []int
	for _, e := range ents {
		if m := sentFile.FindStringSubmatch(e.Name()); m != nil && !e.IsDir() {
			n, _ := strconv.Atoi(m[1])
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func (q *sents) load(part int) ([]sent, error) {
	b, err := os.ReadFile(filepath.Join(q.dir, fmt.Sprintf("%03d.csv", part)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("第 %d 课没有句子", part)
	}
	if err != nil {
		return nil, err
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\ufeff")))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil || len(recs) == 0 {
		return nil, fmt.Errorf("%03d.csv 读不懂：%v", part, err)
	}
	col := map[string]int{}
	for i, h := range recs[0] {
		col[strings.TrimSpace(h)] = i
	}
	for _, need := range []string{"中文", "日文"} {
		if _, ok := col[need]; !ok {
			return nil, fmt.Errorf("%03d.csv 表头缺「%s」", part, need)
		}
	}
	get := func(rec []string, name string) string {
		if i, ok := col[name]; ok && i < len(rec) {
			return strings.TrimSpace(rec[i])
		}
		return ""
	}
	var out []sent
	for _, rec := range recs[1:] {
		x := sent{No: len(out) + 1, Zh: get(rec, "中文"), Ja: get(rec, "日文"), Note: get(rec, "注")}
		if x.Ja == "" {
			continue
		}
		x.Say = plain(x.Ja)
		out = append(out, x)
	}
	return out, nil
}

// pick：没点名哪课，就是上回那课；那课过完了，就是它后面头一个没过完的。要拿着 q.mu。
func (q *sents) pick(parts []int) int {
	for _, p := range parts {
		if p < q.d.Part {
			continue
		}
		if list, err := q.load(p); err == nil && q.d.At[p] < len(list) {
			return p
		}
	}
	return max(q.d.Part, parts[0])
}

// GET /api/sents[?part=6]：这课的句子、过了几句。POST {part, at, no, ok, again, undo}：记一下过到哪。
func (q *sents) handle(w http.ResponseWriter, r *http.Request) {
	parts := q.parts()
	if len(parts) == 0 {
		fail(w, http.StatusNotFound, "没有句子")
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if r.Method == http.MethodPost {
		q.post(w, r)
		return
	}
	part := q.pick(parts)
	if v := r.URL.Query().Get("part"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || !slices.Contains(parts, n) {
			fail(w, http.StatusNotFound, "第 "+v+" 课没有句子")
			return
		}
		part = n
	}
	list, err := q.load(part)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !q.warm[part] && *warm {
		q.warm[part] = true
		go q.s.warmTexts("第 "+strconv.Itoa(part)+" 课的句子", says(list))
	}
	writeJSON(w, map[string]any{"part": part, "last": parts[len(parts)-1], "at": min(q.d.At[part], len(list)), "sents": list})
}

func says(list []sent) []string {
	out := make([]string, len(list))
	for i, x := range list {
		out[i] = x.Say
	}
	return out
}

func (q *sents) post(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Part  int  `json:"part"`
		At    int  `json:"at"`
		No    int  `json:"no"`
		OK    bool `json:"ok"`
		Again bool `json:"again"` // 是「再看一次」那张
		Undo  bool `json:"undo"`
	}
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	list, err := q.load(in.Part)
	if err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	if in.At < 0 || in.At > len(list) || in.No < 1 || in.No > len(list) {
		fail(w, http.StatusBadRequest, "没有这一句")
		return
	}
	oldPart := q.d.Part
	oldAt, had := q.d.At[in.Part]
	q.d.Part, q.d.At[in.Part] = in.Part, in.At
	b, _ := json.MarshalIndent(&q.d, "", " ")
	if err := writeFile(q.path, b); err != nil {
		q.d.Part, q.d.At[in.Part] = oldPart, oldAt
		if !had {
			delete(q.d.At, in.Part)
		}
		fail(w, http.StatusInternalServerError, "存不上："+err.Error())
		return
	}
	x, step, result := list[in.No-1], "句子", "没看懂"
	if in.OK {
		result = "看懂了"
	}
	if in.Again {
		step = "句子再看"
	}
	if in.Undo {
		step, result = "句子撤销", ""
	}
	q.s.logRow([]string{time.Now().Format("15:04:05"), fmt.Sprintf("句%d-%d", in.Part, in.No), strconv.Itoa(in.Part), plain(x.Ja), plain(x.Zh), step, result, "", "", ""})
	writeJSON(w, map[string]int{"at": in.At})
}

// warmTexts：把这几句的读音先合好，省得过到那张再等。
func (s *server) warmTexts(what string, texts []string) {
	if s.ttsKey == "" {
		return
	}
	n := 0
	for _, t := range texts {
		if _, err := os.Stat(s.audioPath(t)); err == nil {
			continue
		}
		if err := s.synthPatient(t); err != nil {
			log.Printf("后台合成%s停了（合好 %d 个）：%v", what, n, err)
			return
		}
		n++
	}
	if n > 0 {
		log.Printf("后台合成%s：合好 %d 个", what, n)
	}
}
