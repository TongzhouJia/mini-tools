package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// 攒词的「整理」：送 Gemini 还原成原型、配中文，回来的程序再核一遍（原型查词表、读音另找一个模型对、ます形自己变）。
// 走的是 Vertex（项目 vertex-jtz，花赠金），令牌现拿 gcloud 的，不存钥匙。

const (
	aiURL     = "https://aiplatform.googleapis.com/v1/projects/vertex-jtz/locations/global/publishers/google/models/%s:generateContent"
	aiProject = "vertex-jtz"
	aiModel   = "gemini-3.5-flash-lite" // 还原、配中文
	yomiModel = "gemini-3.5-flash"      // 只核日语读音：小的那个偶尔念错（弊社 念成 へしゃ），单问读音大的这个三百个词没错过
)

//go:embed zanci_prompt.txt
var sortPrompt string // 一个词一条地整理

//go:embed zanci_split.txt
var splitPrompt string // 从一坨里拆词

//go:embed zanci_irregular.txt
var irregularText string // 不规则动词：原形 过去式 过去分词

var irregular = func() map[string][2]string {
	out := map[string][2]string{}
	for _, l := range strings.Split(irregularText, "\n") {
		if f := strings.Fields(l); len(f) == 3 {
			out[f[0]] = [2]string{f[1], f[2]}
		}
	}
	return out
}()

type aiCard struct {
	Base  string `json:"base"`
	Kana  string `json:"kana"`
	Verb  string `json:"verb"` // 五段、一段、サ変、カ変、无
	Forms string `json:"forms"`
	Zh    string `json:"zh"`
}

type aiItem struct {
	In    string   `json:"in"`
	Lang  string   `json:"lang"`
	Cards []aiCard `json:"cards"`
	Sure  bool     `json:"sure"`
}

// ---------- 调模型 ----------

type m = map[string]any

func object(props ...any) m {
	p, order := m{}, []string{}
	for i := 0; i < len(props); i += 2 {
		k := props[i].(string)
		p[k], order = props[i+1], append(order, k)
	}
	return m{"type": "OBJECT", "properties": p, "required": order, "propertyOrdering": order}
}

func list(of m) m { return m{"type": "ARRAY", "items": of} }

var (
	str      = m{"type": "STRING"}
	aiSchema = list(object(
		"in", str,
		"lang", m{"type": "STRING", "enum": []string{"en", "ja", "zh", "other"}},
		"cards", list(object(
			"base", str,
			"kana", str,
			"verb", m{"type": "STRING", "enum": []string{"无", "五段", "一段", "サ変", "カ変"}},
			"forms", str,
			"zh", str)),
		"sure", m{"type": "BOOLEAN"}))
	splitSchema = list(object("n", m{"type": "INTEGER"}, "words", list(object("w", str, "zh", str))))
	yomiSchema  = list(list(str))
)

// google：到谷歌的连接池，翻译、整理共用。连接一直留着：走梯子新建一条要一两秒，留着的零点几秒。
// 20 秒没动静就探一下还通不通，睡醒、换过节点的死连接自己扔掉。
var google = &http.Client{Transport: &http.Transport{
	Proxy:               http.ProxyFromEnvironment, // 单元里设了 HTTPS_PROXY
	ForceAttemptHTTP2:   true,
	MaxIdleConnsPerHost: 2,
	TLSHandshakeTimeout: 15 * time.Second,
	HTTP2:               &http.HTTP2Config{SendPingTimeout: 20 * time.Second, PingTimeout: 5 * time.Second},
}}

var token struct {
	sync.Mutex
	v  string
	at time.Time
}

// gcloudToken：gcloud 现拿一个令牌，半小时内接着用。
func gcloudToken(ctx context.Context) (string, error) {
	token.Lock()
	defer token.Unlock()
	if token.v != "" && time.Since(token.at) < 30*time.Minute {
		return token.v, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, expand("~/.local/bin/gcloud"), "auth", "print-access-token")
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if s := strings.ToLower(errb.String()); strings.Contains(s, "gcloud auth login") || strings.Contains(s, "reauth") {
			return "", errors.New("谷歌云的登录过期了，在终端里跑一次 gcloud auth login")
		}
		log.Printf("攒词：gcloud：%v %s", err, firstLine(errb.String()))
		return "", errors.New("拿不到谷歌云的令牌，看看梯子通不通")
	}
	token.v, token.at = strings.TrimSpace(out.String()), time.Now()
	return token.v, nil
}

func firstLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160]) + "…"
	}
	return s
}

// askGemini：问一句，照 schema 回 JSON，解到 out 里。
func askGemini(ctx context.Context, model, prompt string, schema m, out any) error {
	cfg := m{"temperature": 0, "responseMimeType": "application/json", "responseSchema": schema, "maxOutputTokens": 60000}
	if model == yomiModel {
		cfg["thinkingConfig"] = m{"thinkingLevel": "MINIMAL"} // 不用想，念就行
	}
	body, _ := json.Marshal(m{
		"contents":         []m{{"role": "user", "parts": []m{{"text": prompt}}}},
		"generationConfig": cfg,
	})
	for try := 1; ; try++ {
		tok, err := gcloudToken(ctx)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf(aiURL, model), bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("x-goog-user-project", aiProject)
		resp, err := google.Do(req)
		var b []byte
		if err == nil {
			b, err = io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			resp.Body.Close()
		}
		if err != nil { // 睡醒以后留着的那条连接多半死了，换条新的再来
			log.Printf("攒词：%s 第 %d 回：%v", model, try, err)
			google.CloseIdleConnections()
			if try < 3 && ctx.Err() == nil {
				time.Sleep(time.Second)
				continue
			}
			return errors.New("连不上谷歌，看看梯子通不通")
		}
		switch code := resp.StatusCode; {
		case code == http.StatusOK:
		case code == http.StatusUnauthorized && try == 1: // 令牌过期了，换一个再来
			token.Lock()
			token.v = ""
			token.Unlock()
			continue
		case code == http.StatusTooManyRequests || code >= 500:
			if try < 3 && ctx.Err() == nil {
				time.Sleep(time.Duration(try) * 2 * time.Second)
				continue
			}
			return fmt.Errorf("谷歌那边忙不过来（%d）", code)
		default:
			return fmt.Errorf("模型 %s 回了 %d：%s", model, code, firstLine(string(b)))
		}
		var r struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal(b, &r); err != nil || len(r.Candidates) == 0 {
			return fmt.Errorf("模型 %s 回的看不懂：%s", model, firstLine(string(b)))
		}
		c := r.Candidates[0]
		if c.FinishReason == "MAX_TOKENS" {
			return errors.New("一回太多，模型没写完，分两回来")
		}
		text := ""
		for _, p := range c.Content.Parts {
			if !p.Thought {
				text += p.Text
			}
		}
		if err := json.Unmarshal([]byte(text), out); err != nil {
			return fmt.Errorf("模型 %s 回的不是想要的样子（%s）：%s", model, c.FinishReason, firstLine(text))
		}
		return nil
	}
}

const yomiPrompt = `下面每个日语词怎么念？写平假名（送假名也写全）。一个词一个数组，按原来的次序，一条不落；平时有两种念法都常用的，两个都写，最常用的放前面；只有一种念法就只写一个。
`

// known：掺在里头一起问的，答案早知道。只问一两个词时它会胡来（譲ります 念成 げげもち），掺十个就稳了；
// 哪个答错了，这一趟的全不信。
var known = [][2]string{{"手紙", "てがみ"}, {"電話します", "でんわします"}, {"食べます", "たべます"}, {"新聞", "しんぶん"}, {"飲みます", "のみます"},
	{"会社", "かいしゃ"}, {"学生", "がくせい"}, {"買います", "かいます"}, {"時間", "じかん"}, {"起きます", "おきます"}}

// yomi：每个词的常用读音，最常用的在前。答得不可信的词不在里头。
func (z *zanci) yomi(ctx context.Context, words []string) (map[string][]string, error) {
	out := map[string][]string{}
	for len(words) > 0 {
		n := min(40, len(words))
		var ask []string
		for _, k := range known {
			ask = append(ask, k[0])
		}
		ask = append(ask[:5:5], append(append([]string{}, words[:n]...), ask[5:]...)...)
		var got [][]string
		if err := z.ai(ctx, yomiModel, yomiPrompt+numbered(ask), yomiSchema, &got); err != nil {
			return nil, err
		}
		ok := len(got) == len(ask)
		for i := 0; ok && i < len(known); i++ {
			at := i
			if i >= 5 {
				at += n
			}
			ok = slices.Contains(got[at], known[i][1])
		}
		if ok {
			for i, w := range words[:n] {
				out[w] = got[5+i]
			}
		} else {
			log.Printf("攒词：%s 这一趟读音答得不对，不算数", yomiModel)
		}
		words = words[n:]
	}
	return out, nil
}

// checkKana：读音拿另一个模型对一遍。对不上的再问一回，两回都这么说才换成它的；换完还跟日文对不上的把读音清空。
func (z *zanci) checkKana(ctx context.Context, cs []*cand) error {
	fits := func(c *cand, k string) bool {
		return kanaFits(c.Ja, k) && (!strings.HasSuffix(c.Ja, "ます") || strings.HasSuffix(k, "ます"))
	}
	has := func(ks []string, k string) bool {
		return slices.ContainsFunc(ks, func(x string) bool { return hira(x) == hira(k) })
	}
	var before map[string][]string
	for round := 1; round <= 2 && len(cs) > 0; round++ {
		var words []string
		for _, c := range cs {
			if !slices.Contains(words, c.Ja) {
				words = append(words, c.Ja)
			}
		}
		said, err := z.yomi(ctx, words)
		if err != nil {
			return err
		}
		var left []*cand
		for _, c := range cs {
			if fits(c, c.Side) && has(said[c.Ja], c.Side) {
				continue
			}
			left = append(left, c)
			if round == 1 {
				continue
			}
			keep := fits(c, c.Side)
			for _, k := range append(append([]string{}, said[c.Ja]...), before[c.Ja]...) {
				if fits(c, k) && (has(said[c.Ja], k) && has(before[c.Ja], k) || !keep) {
					log.Printf("攒词：%s 的读音 %s → %s", c.Ja, c.Side, k)
					c.Side, keep = k, true
					break
				}
			}
			if !keep {
				c.Side = ""
			}
		}
		before, cs = said, left
	}
	return nil
}

func numbered(ss []string) string {
	var b strings.Builder
	for i, s := range ss {
		fmt.Fprintf(&b, "%d. %s\n", i+1, s)
	}
	return b.String()
}

// ---------- 对照用的词表 ----------

type refs struct {
	en   map[string]word   // 正背的英语词表：小写英文 → 那张卡
	ja   map[string][]word // 正背的日语词表：日文 → 那几张卡
	dict map[string]bool   // 英语词典：正背的＋专八那份＋系统自带的，小写
}

// 英语原型去哪几份词表里查，没有的文件就算了。
var enDicts = []string{
	"~/go-projects/my-toolbox/data/vocabulary_comparison/vocab.csv",
	"/usr/share/dict/words",
	"/usr/share/hunspell/en_US.dic",
}

func (z *zanci) refs() *refs {
	r := &refs{en: map[string]word{}, ja: map[string][]word{}, dict: map[string]bool{}}
	words, _, _ := loadWords(z.enDir)
	for _, w := range words {
		k := strings.ToLower(w.Ja)
		if _, dup := r.en[k]; !dup && !w.Caught {
			r.en[k] = w
		}
		r.dict[k] = true
	}
	words, _, _ = loadWords(z.jaDir)
	for _, w := range words {
		r.ja[w.Ja] = append(r.ja[w.Ja], w)
	}
	for _, p := range enDicts {
		f, err := os.Open(expand(p))
		if err != nil {
			continue
		}
		if strings.EqualFold(filepath.Ext(p), ".csv") {
			cr := csv.NewReader(f)
			cr.FieldsPerRecord, cr.LazyQuotes = -1, true
			for {
				rec, err := cr.Read()
				if err != nil {
					break
				}
				r.dict[strings.ToLower(strings.TrimSpace(strings.TrimPrefix(rec[0], "\ufeff")))] = true
			}
		} else {
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				w, _, _ := strings.Cut(sc.Text(), "/") // hunspell 的在斜杠后面带变化规则
				r.dict[strings.ToLower(w)] = true
			}
		}
		f.Close()
	}
	return r
}

// ---------- 核：英语 ----------

var enTok = regexp.MustCompile(`[A-Za-z0-9]+(?:['.&-][A-Za-z0-9]+)*`)

func enTokens(s string) []string {
	return enTok.FindAllString(strings.ToLower(strings.ReplaceAll(s, "’", "'")), -1)
}

// inDict：每个词都查得到才算；带连字符的整个查不到就拆开查。
func (r *refs) inDict(base string) bool {
	if r.dict[strings.ToLower(base)] {
		return true
	}
	ts := enTokens(base)
	for _, t := range ts {
		if r.dict[t] {
			continue
		}
		parts := strings.Split(t, "-")
		if len(parts) < 2 {
			return false
		}
		for _, p := range parts {
			if !r.dict[p] {
				return false
			}
		}
	}
	return len(ts) > 0
}

func cutLast(s string, n int) string { return s[:max(0, len(s)-n)] }

// regular：规则变化能变出来的样子。past 只要过去式，plural 只要复数。
func regular(w string) (plural, past, rest map[string]bool) {
	plural, past, rest = map[string]bool{}, map[string]bool{}, map[string]bool{}
	if w == "" {
		return
	}
	last := w[len(w)-1:]
	twice := w + last // 双写：stop → stopped
	plural[w+"s"], plural[w+"es"] = true, true
	past[w+"ed"], past[twice+"ed"] = true, true
	for _, e := range []string{"ing", "er", "est"} {
		rest[w+e], rest[twice+e] = true, true
	}
	switch {
	case strings.HasSuffix(w, "ie"):
		past[w+"d"], rest[cutLast(w, 2)+"ying"] = true, true
	case last == "e":
		past[w+"d"], rest[cutLast(w, 1)+"ing"], rest[w+"r"], rest[w+"st"] = true, true, true, true
	case last == "y":
		s := cutLast(w, 1)
		plural[s+"ies"], past[s+"ied"], rest[s+"ier"], rest[s+"iest"] = true, true, true, true
	}
	rest[w+"'s"], rest[w+"s'"] = true, true
	return
}

var brit = strings.NewReplacer("isation", "ization", "ise", "ize", "ising", "izing", "ised", "ized", "yse", "yze", "ysing", "yzing", "ysed", "yzed",
	"our", "or", "ogue", "og", "tre", "ter", "ence", "ense", "ll", "l", "ae", "e", "oe", "e", "que", "ck", "grey", "gray")

// tidyForms：「变化」栏只留不规则的。小模型在这栏爱胡写（redundancy 写成 redundancy, redundancies），
// 动词查自己那张表；表里没有的，看着像样才用它的。
func tidyForms(base, forms string) string {
	forms = strings.TrimSpace(strings.NewReplacer("，", ",", "、", ",", "’", "'").Replace(forms))
	if forms == "" {
		return ""
	}
	low := strings.ToLower(base)
	plural, past, rest := regular(low)
	plurals := func(v string) string {
		if v = strings.TrimSpace(strings.TrimPrefix(v, "：")); v == "" || plural[strings.ToLower(v)] || !enOnly(v) {
			return ""
		}
		return "复数 " + v
	}
	if v, ok := strings.CutPrefix(forms, "复数"); ok {
		return plurals(v)
	}
	if v, ok := strings.CutPrefix(forms, "英式"); ok {
		v = strings.TrimSpace(strings.TrimPrefix(v, "："))
		if v == base || !enOnly(v) || brit.Replace(strings.ToLower(v)) != brit.Replace(low) {
			return ""
		}
		return "英式 " + v
	}
	head, tail, _ := strings.Cut(low, " ") // 词组变的是头一个词：take over → took over
	if tail != "" {
		tail = " " + tail
	}
	if p, ok := irregular[head]; ok {
		return p[0] + tail + ", " + p[1] + tail
	}
	a, b, ok := strings.Cut(forms, ",")
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if !ok || !enOnly(a) || !enOnly(b) {
		return ""
	}
	if strings.HasSuffix(b, "s") { // leaf, leaves：把单复数当过去式写了
		return plurals(b)
	}
	if _, reg, _ := regular(head); tail != "" && reg[strings.TrimSuffix(strings.ToLower(a), tail)] {
		return ""
	}
	if past[strings.ToLower(a)] || rest[strings.ToLower(a)] || rest[strings.ToLower(b)] {
		return ""
	}
	return a + ", " + b
}

func enOnly(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r > 0x7f || !(unicode.IsLetter(r) || strings.ContainsRune(" -'", r)) }) < 0
}

// enRelated：他记的那几个字里找得到 base 的变形。模型认错词、改了错字的，这儿对不上。
func enRelated(in, base, forms string) bool {
	ins := enTokens(in)
	odd := map[string]bool{} // 不规则变化里写着的
	for _, t := range enTokens(forms) {
		odd[t] = true
	}
	inflected := func(i, b string) bool {
		plural, past, rest := regular(b)
		return i == b || plural[i] || past[i] || rest[i]
	}
	same := func(i, b string) bool {
		p := irregular[b]
		return odd[i] || i == p[0] || i == p[1] || inflected(i, b) || inflected(brit.Replace(i), brit.Replace(b)) || b == "have" && (i == "has" || i == "had")
	}
	need := 0
	for _, b := range enTokens(base) {
		switch b { // 词组里补上的虚词不看：fed up with → be fed up with
		case "be", "a", "an", "the", "sb", "sth", "someone", "something", "one's", "oneself":
			continue
		}
		need++
		hit := false
		for _, i := range ins {
			hit = hit || same(i, b)
		}
		if !hit {
			return false
		}
	}
	return need > 0 || strings.EqualFold(strings.TrimSpace(in), base)
}

func (r *refs) enCard(in string, a aiCard) (c cand, doubt string) {
	c = cand{Ja: strings.TrimSpace(strings.ReplaceAll(a.Base, "’", "'")), Zh: tidyZh(a.Zh)}
	forms := a.Forms
	if head, _, _ := strings.Cut(strings.ToLower(c.Ja), " "); forms == "" { // 他记的就是不规则的那个变形，模型没写「变化」：补上
		if p, ok := irregular[head]; ok && p[0] != head && (slices.Contains(enTokens(in), p[0]) || slices.Contains(enTokens(in), p[1])) {
			forms = p[0] + ", " + p[1]
		}
	}
	c.Side = tidyForms(c.Ja, forms)
	if !enRelated(in, c.Ja, a.Forms) {
		doubt = "还原成这个对吗"
	}
	if w, ok := r.en[strings.ToLower(c.Ja)]; ok { // 正背的词表里有：中文、变化用那张写好的
		return cand{Ja: w.Ja, Side: w.Kana, Zh: w.Zh}, doubt
	}
	if doubt == "" && !r.inDict(c.Ja) {
		doubt = "词典里查不到"
	}
	return c, doubt
}

// tidyZh：标点归成一个样子：意思相近的用「、」，不同的用「；」。
func tidyZh(s string) string {
	return strings.TrimRight(strings.TrimSpace(strings.NewReplacer(";", "；", ",", "、", "，", "、", "\n", "；").Replace(s)), "。；、")
}

// ---------- 核：日语 ----------

func isKana(r rune) bool { return r >= 0x3041 && r <= 0x30fa || r == 'ー' }

func isHan(r rune) bool { return unicode.Is(unicode.Han, r) } // 々 也算

func hasHan(s string) bool { return strings.IndexFunc(s, isHan) >= 0 }

func allKana(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return !isKana(r) && r != '・' }) < 0
}

// hira：片假名换成平假名，好比较。
func hira(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'ァ' && r <= 'ヶ' {
			return r - 0x60
		}
		return r
	}, s)
}

// kanaFits：读音全是假名，而且日文里的假名照次序都在读音里、位置对得上（汉字连着的一段至少念一个音）。
// 開きます 念 あきます、ひらきます 都行，念 あき 不行；亡くなる 念 なくなると 不行。
func kanaFits(ja, kana string) bool {
	if !allKana(kana) {
		return false
	}
	var re strings.Builder
	re.WriteString("^")
	wild := false
	for _, r := range hira(ja) {
		if isKana(r) && r != 'ゕ' && r != 'ゖ' { // 一ヶ月 的 ヶ 念 か
			re.WriteString(regexp.QuoteMeta(string(r)))
			wild = false
		} else if !wild {
			re.WriteString(".+")
			wild = true
		}
	}
	return regexp.MustCompile(re.String() + "$").MatchString(hira(kana))
}

var (
	toI = map[rune]rune{'う': 'い', 'く': 'き', 'ぐ': 'ぎ', 'す': 'し', 'つ': 'ち', 'ぬ': 'に', 'ぶ': 'び', 'む': 'み', 'る': 'り'}
	// 不照规矩来的敬语
	politeI = [][2]string{{"いらっしゃる", "いらっしゃいます"}, {"おっしゃる", "おっしゃいます"}, {"仰る", "仰います"}, {"くださる", "くださいます"},
		{"下さる", "下さいます"}, {"なさる", "なさいます"}, {"ござる", "ございます"}}
)

const iAndE = "いきしちにひみりぎじぢびぴえけせてねへめれげぜでべぺ"

// verbClass：模型说的类别不合规矩的改过来：る 前面不是い段え段的不会是一段，…れる 不会是五段（行われる）。
func verbClass(kana, verb string) string {
	r := []rune(hira(kana))
	if len(r) < 2 || r[len(r)-1] != 'る' {
		if verb == "一段" && !strings.HasSuffix(string(r), "ます") { // 見ます：模型直接给了ます形
			return "五段"
		}
		return verb
	}
	switch prev := r[len(r)-2]; {
	case verb == "一段" && !strings.ContainsRune(iAndE, prev):
		return "五段"
	case verb == "五段" && prev == 'れ':
		return "一段"
	}
	return verb
}

// toMasu：日文和假名一起变成ます形，变不成的回空的。模型直接给了ます形的不动：五段的ます形，ます 前头一定是い段；
// 不是い段的是 励ます、覚ます、だます 这种，辞书形自己就拿 ます 收尾，照样要变（励まします）。
func toMasu(base, kana, verb string) (string, string) {
	verb = verbClass(kana, verb)
	if s, ok := strings.CutSuffix(hira(kana), "ます"); ok {
		if r, _ := utf8.DecodeLastRuneInString(s); verb != "五段" || strings.ContainsRune("いきしちにひみりぎじぢびぴ", r) {
			return base, kana
		}
	}
	return masu(base, verb), masu(kana, verb)
}

// masu：辞书形 → ます形；词尾不对回空的。
func masu(dict, verb string) string {
	cut := func(suf, to string) string {
		if s, ok := strings.CutSuffix(dict, suf); ok {
			return s + to
		}
		return ""
	}
	switch verb {
	case "五段":
		for _, p := range politeI {
			if s := cut(p[0], p[1]); s != "" {
				return s
			}
		}
		r := []rune(dict)
		if len(r) < 2 || toI[r[len(r)-1]] == 0 {
			return ""
		}
		return string(r[:len(r)-1]) + string(toI[r[len(r)-1]]) + "ます"
	case "一段":
		return cut("る", "ます")
	case "サ変":
		if s := cut("する", "します"); s != "" {
			return s
		}
		return cut("ずる", "じます")
	case "カ変":
		if s := cut("来る", "来ます"); s != "" {
			return s
		}
		return cut("くる", "きます")
	}
	return ""
}

// jaRelated：他记的字里找得到原型不变的那截（減らしました 里有 減ら，高くなかった 里有 高）。
func jaRelated(in, base, kana, verb string) bool {
	in = hira(in)
	stem := func(s string) string {
		r := []rune(hira(s))
		n := 0
		switch {
		case verb == "サ変":
			n = 2
		case verb != "" || len(r) > 1 && r[len(r)-1] == 'い' && !strings.Contains(in, string(r)): // 动词去掉词尾；形容词去掉い
			n = 1
		}
		return string(r[:max(0, len(r)-n)])
	}
	if verb == "カ変" {
		return strings.ContainsAny(in, "来きくこ")
	}
	for _, s := range []string{stem(base), stem(kana)} {
		if s != "" && strings.Contains(in, s) {
			return true
		}
	}
	return verb == "サ変" && stem(base) == "" // 光一个 する
}

func jaCard(in string, a aiCard) (c cand, doubt string) {
	clean := func(s string) string { return strings.Trim(strings.Join(strings.Fields(s), ""), "～〜。、「」") }
	base, kana, verb := clean(a.Base), clean(a.Kana), a.Verb
	switch r := []rune(base); { // 说是动词、词尾不是动词的（変更、静か）按名词算
	case verb == "无", verb == "サ変" && !strings.HasSuffix(base, "する") && !strings.HasSuffix(base, "ずる"),
		!strings.HasSuffix(base, "ます") && len(r) > 0 && toI[r[len(r)-1]] == 0:
		verb = ""
	case verb == "サ変" && strings.HasSuffix(base, "する") && !strings.HasSuffix(kana, "する"):
		kana += "する"
	}
	if allKana(base) {
		kana = base
	}
	if !jaRelated(in, base, kana, verb) {
		doubt = "还原成这个对吗"
	}
	if verb != "" {
		b, k := toMasu(base, kana, verb)
		if b == "" {
			doubt = "变不成ます形"
		} else {
			base, kana = b, k
		}
	}
	c = cand{Ja: base, Side: kana, Zh: tidyZh(a.Zh)}
	if strings.IndexFunc(c.Zh, isKana) >= 0 {
		doubt = "中文里混进了假名"
	}
	return c, doubt
}

// asSeen：他记的是假名，卡片上也写假名（汉字写法留着认「已经在背」用）。
func asSeen(in string, c cand) cand {
	if !hasHan(in) && hasHan(c.Ja) && allKana(c.Side) {
		c.Alt, c.Ja = c.Ja, c.Side
	}
	return c
}

// ---------- 一拨词：送去整理、核完，回每条的结论 ----------

// raw：要整理的一个词：他记的原样，和他在旁边注的中文（没注就空着）。
type raw struct{ Text, Note string }

// split：从贴的一坨里把词拆出来。先拆、再一个一个整理：一回干完的话，一行里有几个词时常漏掉、混成一条；
// 按行给它、一行回一个数组，就不混了。
func (z *zanci) split(ctx context.Context, text string) ([]raw, error) {
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	var got []struct {
		Words []struct{ W, Zh string }
	}
	if err := z.ai(ctx, aiModel, splitPrompt+numbered(lines), splitSchema, &got); err != nil {
		return nil, err
	}
	var out []raw
	seen := map[string]bool{}
	for _, l := range got {
		for _, w := range l.Words {
			t := strings.Join(strings.Fields(w.W), " ")
			if k := strings.ToLower(t); t != "" && !seen[k] {
				seen[k] = true
				out = append(out, raw{t, strings.TrimSpace(w.Zh)})
			}
		}
	}
	return out, nil
}

// sortPasted：贴的一坨 → 每个词的结论。整句不送去整理；词多了分几拨一起送。
func (z *zanci) sortPasted(ctx context.Context, text string) ([]*item, error) {
	raws, err := z.split(ctx, text)
	if err != nil {
		return nil, err
	}
	items := make([]*item, len(raws))
	var words []raw
	var at []int
	for i, r := range raws {
		if lang := detectLang(r.Text); lang != "ja" && lang != "en" {
			items[i] = &item{In: r.Text, Lang: "zh", State: stSkip, Why: "中文"}
		} else if !isWord(lang, r.Text) {
			items[i] = &item{In: r.Text, Lang: lang, State: stSkip, Why: notWord(lang, r.Text)}
		} else {
			words, at = append(words, r), append(at, i)
		}
	}
	var wg sync.WaitGroup
	errs := make([]error, (len(words)+sortChunk-1)/sortChunk)
	for c := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			from, to := c*sortChunk, min((c+1)*sortChunk, len(words))
			got, err := z.organize(ctx, words[from:to])
			errs[c] = err
			for i, it := range got {
				if it == nil {
					it = &item{In: words[from+i].Text, Lang: detectLang(words[from+i].Text), State: stSkip, Why: unclear}
				}
				items[at[from+i]] = it
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return items, nil
}

// organize：一个词一条地送去整理、核完，回的跟 raws 一一对上，模型漏掉的、认得但没给中文的是 nil。
func (z *zanci) organize(ctx context.Context, raws []raw) ([]*item, error) {
	lines := make([]string, len(raws))
	for i, r := range raws {
		if lines[i] = r.Text; r.Note != "" {
			lines[i] += "（他注的：" + r.Note + "）"
		}
	}
	var got []aiItem
	if err := z.ai(ctx, aiModel, sortPrompt+numbered(lines), aiSchema, &got); err != nil {
		return nil, err
	}
	r := z.refs()
	items := make([]*item, len(raws))
	var doubt []*cand // 读音要核的
	for i, a := range align(raws, got) {
		if a.Lang == "" { // 模型漏了这条
			continue
		}
		it := r.judge(a, raws[i])
		if it == nil {
			continue
		}
		for n := range it.Cards {
			if c := &it.Cards[n]; it.Lang == "ja" && !allKana(c.Ja) && !r.sameKana(*c) {
				doubt = append(doubt, c)
			}
		}
		items[i] = it
	}
	if err := z.checkKana(ctx, doubt); err != nil {
		return nil, err
	}
	for _, it := range items {
		if it == nil {
			continue
		}
		if it.Lang == "ja" {
			var ok []cand
			for _, c := range it.Cards {
				if c.Side != "" { // 读音怎么都对不上的，这个候选不要
					ok = append(ok, asSeen(it.In, c))
				}
			}
			it.Cards = ok
		}
		it.settle()
	}
	return items, nil
}

// align：一条对一条。条数一样就按次序对，不然按原文找。
func align(raws []raw, got []aiItem) []aiItem {
	if len(got) == len(raws) {
		return got
	}
	out := make([]aiItem, len(raws))
	for i, r := range raws {
		for _, a := range got {
			if strings.EqualFold(strings.TrimSpace(a.In), r.Text) {
				out[i] = a
				break
			}
		}
	}
	return out
}

const ( // 没收的原因
	whole   = "整句"
	oddOne  = "不像词"
	unclear = "看不出是什么词"
)

// notWord：isWord 说不是词的，说说为什么。
func notWord(lang, s string) string {
	if isShort(lang, s) {
		return oddOne
	}
	return whole
}

// judge：一条整理回来的 → 卡片候选＋哪儿信不过。认出了词、没给中文的回 nil，跟漏了一样再问一回。
func (r *refs) judge(a aiItem, src raw) *item {
	in := src.Text
	it := &item{In: in, Lang: a.Lang}
	if a.Lang == "zh" {
		it.State, it.Why = stSkip, "中文"
		return it
	}
	broken := false // 模型认出了词、没给中文
	for _, x := range a.Cards {
		if strings.TrimSpace(x.Base) == "" || tidyZh(x.Zh) == "" {
			broken = broken || isWord(detectLang(x.Base), x.Base)
			continue
		}
		if lang := map[bool]string{true: "ja", false: "en"}[strings.IndexFunc(x.Base, func(r rune) bool { return isKana(r) || isHan(r) }) >= 0]; it.Lang != lang {
			it.Lang = lang // 模型标成 other 的，照卡片是哪门算哪门
		}
		if !isWord(it.Lang, x.Base) {
			continue // 整句
		}
		var c cand
		var doubt string
		if it.Lang == "en" {
			c, doubt = r.enCard(in, x)
		} else {
			c, doubt = jaCard(in, x)
		}
		if doubt != "" && it.Why == "" {
			it.Why = doubt
		}
		if !it.has(c) {
			it.Cards = append(it.Cards, c)
		}
	}
	if len(it.Cards) == 0 && broken {
		return nil
	}
	if lang := detectLang(in); len(it.Cards) == 0 && (a.Sure || !isWord(lang, in)) {
		it.State, it.Why = stSkip, notWord(lang, in)
		return it
	}
	if len(it.Cards) > 1 {
		if n := hinted(src.Note, it.Cards); n >= 0 { // 他注了中文，只有一张对得上
			it.Cards = it.Cards[n : n+1]
		}
	}
	if !a.Sure && it.Why == "" {
		it.Why = "拿不准"
	}
	return it
}

// settle：候选都核完了，定这条是直接进、还是等他点。
func (it *item) settle() {
	if it.State != "" {
		return
	}
	switch {
	case len(it.Cards) == 0: // 没有候选，问他也只能扔
		it.State, it.Why = stSkip, unclear
	case len(it.Cards) > 1:
		it.State, it.Why = stAsk, "是哪个"
	case it.Why != "":
		it.State = stAsk
	default:
		it.State = stIn
	}
}

func (it *item) has(c cand) bool {
	for _, x := range it.Cards {
		if x.Ja == c.Ja && x.Side == c.Side {
			return true
		}
	}
	return false
}

// hinted：他注的中文只跟一张卡对得上，就是那张；不然 -1。
func hinted(note string, cs []cand) int {
	hit := -1
	for i, c := range cs {
		for _, s := range strings.FieldsFunc(c.Zh, func(r rune) bool { return strings.ContainsRune("；、，（）/", r) }) {
			if hasHan(s) && (strings.Contains(note, s) || note != "" && strings.Contains(s, note)) {
				if hit >= 0 && hit != i {
					return -1
				}
				hit = i
			}
		}
	}
	return hit
}

// sameKana：词表里有一样的日文、一样的读音，不用再核。
func (r *refs) sameKana(c cand) bool {
	for _, w := range r.ja[c.Ja] {
		if hira(w.Kana) == hira(c.Side) {
			return true
		}
	}
	return false
}
