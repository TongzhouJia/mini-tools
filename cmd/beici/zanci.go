package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// 攒词：在电脑上看到不认识的英语、日语词，选中按小键盘「/」，念出来、弹一条翻译、记下来；
// 夜里（过了凌晨 4 点）把前一天记的整理成原型，写进 生词插队.csv，第二天排在新词最前面。
// 手机上看到的贴到首页那个框里，当场整理、当场进。
// 整个归日语那份进程管（:8097），英语那份的页面转过来问（zanciProxy）。
//
// 这个文件：记、翻译、弹通知、接口。整理和核对在 zanci_ai.go，写进词表、排在哪一课在 zanci_deck.go。

const zanciHelp = `攒词（两份的首页都有，数据是同一份，归日语那份进程管）：
  在电脑上看到不认识的英语、日语词，选中，按一下小键盘「/」：念出来（借划词翻译扩展的朗读）、弹一条翻译、顺手记下。
  · 只记词：英语四个单词以内、日语 12 个字以内，里头没有句子标点。长的照念照翻，通知里带一句「太长，没记」；中文不记。
    英语里夹着数字、斜杠、下划线的是设备名、路径、命令（enp7s0、/etc/hosts、max_fails），也不记，带一句「不像词，没记」。
    同一天同一个词只记一次。通知几秒自己收，不留在通知列表里；连着查，后一条把前一条换掉。
  · 过了凌晨 4 点，程序自己把前一天记的送去整理（一分钟看一眼，电脑睡着了就醒来补；没成功过几分钟再试，不会丢）：
    还原成原型、配中文，日语动词一律ます形。核过了直接进背单词，排在接下来要学的新词最前面。
  · 手机上看到的、记在待办里的，整坨贴进首页那个框，按 Ctrl+回车，当场整理、当场进。每条都能撤掉（已经开始背的撤不了）。
  · 拿不准的（left 是左边还是 leave）、词典里查不到的不进，列在那一块最上面，点一下候选就进，或者扔掉。
    连是什么词都看不出来的直接不要，当天在「没收的」里提一句，不用他动手。
  进到哪：日语写进 日语/词句/按份拆分/生词插队.csv（来源写「攒词」，份＝接下来要学的那一课，一课最多多塞 10 个，多的往后几课排），
    再往 日语/生词积累.csv 记一份；英语写进 英语/词句/按份拆分/生词插队.csv，不管第几份都先出。
    已经在背的跳过；以前标过完全会、毕业了又来查的，当新卡再进一次。
  怎么核：英语原型在正背的词表、专八那份、系统自带的词典里查得到，还得真是选中那个词变来的；正背的词表里有的，中文用那边写好的。
    日语读音另找一个模型单问一遍，对不上换成它的；ます形程序自己变。
  整理用 Gemini（Vertex 上的 gemini-3.5-flash-lite，读音用 gemini-3.5-flash 核；项目 vertex-jtz，花赠金，令牌现拿 gcloud 的）。
    要求写在 zanci_prompt.txt，从贴的一坨里拆词的在 zanci_split.txt。翻译是谷歌翻译（-env 文件里的 GOOGLE_TRANSLATE_API_KEY）。都要走梯子。
  按键那一头：~/.local/libexec/numpad-key 的「小键盘 /」→ zanci-key.py，读选中的字，POST 到 /api/zanci/look（只收本机的）。
  存在哪：日语那份 -data 下的 攒词.json（按「/」记的、整理的结果、等他点的），一个月前了结的自己清掉。
`

const (
	caughtSrc  = "攒词"      // 生词插队.csv 的「来源」写这个的，排在新词最前面
	perLesson  = 10        // 日语一课最多多塞几个
	maxWordsEn = 4         // 英语几个单词以内算词
	maxRunesJa = 12        // 日语几个字以内算词
	maxTrans   = 500       // 翻译最多翻这么多字，再长通知里也露不下
	maxPaste   = 6000      // 一回最多贴这么多字
	sortChunk  = 40        // 夜里一次送几个词
	keepDays   = 30        // 了结的留几天
	maxMissed  = 3         // 模型漏了几回就算看不出是什么词，不要了
	lookedBy   = "按键"      // item.From
	pastedBy   = "贴的"      // item.From
	zanciFile  = "攒词.json" // 在日语那份 -data 下
)

const (
	stIn   = "in"   // 进了背单词
	stAsk  = "ask"  // 拿不准，等他点
	stSkip = "skip" // 没收：已经在背、整句、中文、看不出是什么词
	stGone = "gone" // 他撤掉、扔掉的
)

// look：按「/」记的一个词。
type look struct {
	Day    string `json:"day"`
	Time   string `json:"time"`
	Text   string `json:"text"`
	Lang   string `json:"lang"`
	Zh     string `json:"zh,omitempty"`     // 弹出来的那条翻译
	Done   bool   `json:"done,omitempty"`   // 整理过了
	Missed int    `json:"missed,omitempty"` // 送去整理、模型没回这个词，几回了
}

// cand：一张卡片。
type cand struct {
	Ja   string `json:"ja"`             // 日文（动词ます形）或英文
	Side string `json:"kana,omitempty"` // 假名；英语是「变化」
	Zh   string `json:"zh"`
	Alt  string `json:"alt,omitempty"` // 日语：他记的是假名时的汉字写法，只用来认是不是已经在背
}

// item：整理出来的一个词。
type item struct {
	ID    int    `json:"id"`
	Day   string `json:"day"`  // 哪天整理的
	Lot   int    `json:"lot"`  // 第几拨，同一拨的一样，越新越大
	From  string `json:"from"` // 按键 / 贴的
	In    string `json:"in"`   // 他记的原样
	Lang  string `json:"lang"`
	State string `json:"state"`
	Why   string `json:"why,omitempty"`
	Cards []cand `json:"cards,omitempty"` // 候选；进了的只剩进去的那张
	Card  string `json:"card,omitempty"`  // 进了的：生词插队.csv 里的序号
	Part  int    `json:"part,omitempty"`  // 进了第几课
	Noted bool   `json:"noted,omitempty"` // 往 生词积累.csv 也记了一份，撤的时候一起拿掉
}

type zanciData struct {
	Looks []*look        `json:"looks"`
	Items []*item        `json:"items"`
	NoID  int            `json:"noId"`   // item 编到几号
	Cards map[string]int `json:"cardNo"` // 每门的 生词插队 编到几号：撤掉的号不再用，免得接上别的词的进度
}

type zanci struct {
	path         string
	jaDir, enDir string // 两门的 按份拆分
	enState      string // 英语那份的 state.json，只看不写
	jaState      func() map[string]*wordState

	mu   sync.Mutex // 管下面这些和词表的写
	d    zanciData
	err  string    // 上回自动整理为啥没成
	next time.Time // 没成的话几点再试
	fail int       // 连着几回没成
	seq  int       // 第几次按「/」：慢回来的旧翻译别盖掉新的

	run sync.Mutex // 一次只整理一拨

	// 往外伸手的几样，测试里换成假的
	ai  func(ctx context.Context, model, prompt string, schema m, out any) error
	tr  func(ctx context.Context, text, lang string) (string, error)
	pop func(title, body string)
}

func newZanci(s *server, enDir, enData string) (*zanci, error) {
	z := &zanci{path: filepath.Join(s.data, zanciFile), jaDir: s.dir, enDir: enDir, enState: filepath.Join(enData, "state.json"),
		ai: askGemini, pop: (&popup{}).show}
	key := readKey(expand(*envFile), "GOOGLE_TRANSLATE_API_KEY")
	z.tr = func(ctx context.Context, text, lang string) (string, error) { return translate(ctx, key, text, lang) }
	z.jaState = func() map[string]*wordState {
		s.mu.Lock()
		defer s.mu.Unlock()
		out := make(map[string]*wordState, len(s.state)) // 改状态都是换新的一份，这儿只抄指针就行
		for id, st := range s.state {
			out[id] = st
		}
		return out
	}
	b, err := os.ReadFile(z.path)
	if err == nil {
		err = json.Unmarshal(b, &z.d)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s 读不懂（%v），先别动它，找我看看", z.path, err)
	}
	if z.d.Cards == nil {
		z.d.Cards = map[string]int{}
	}
	return z, nil
}

// save：先清掉一个月前了结的，再存。要拿着 z.mu。
func (z *zanci) save() error {
	old := addDays(today(), -keepDays)
	looks, items := z.d.Looks[:0:0], z.d.Items[:0:0]
	for _, l := range z.d.Looks {
		if !l.Done || l.Day >= old {
			looks = append(looks, l)
		}
	}
	for _, it := range z.d.Items {
		if it.State == stAsk || it.Day >= old {
			items = append(items, it)
		}
	}
	z.d.Looks, z.d.Items = looks, items
	b, err := json.MarshalIndent(&z.d, "", " ")
	if err != nil {
		return err
	}
	return writeFile(z.path, b)
}

// writeFile：先写旁边的临时文件再换上，写一半断电也不会坏了原来的。临时文件点开头，读词表时不认。
func writeFile(path string, b []byte) error {
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------- 判：哪门、是词还是句子 ----------

// detectLang：跟划词翻译扩展（quick-task 的 tts.js）一个判法，两边念的、翻的才对得上。没有字母也没有汉字假名回空的。
func detectLang(s string) string {
	var kana, han, latin int
	zh := false
	for _, r := range s {
		switch {
		case r >= 0x3040 && r <= 0x30ff:
			kana++
		case r >= 0x4e00 && r <= 0x9fff:
			han++
			zh = zh || onlySimplified(r)
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
			latin++
		case r == '，' || r == '；':
			zh = true
		}
	}
	switch {
	case kana+han == 0 && latin == 0:
		return ""
	case latin > 2*(kana+han):
		return "en"
	case kana > 0:
		return "ja"
	case zh:
		return "zh"
	}
	return "ja" // 只有汉字的（接続、説明、大学）当日语；「好的」这种两边都有的短中文漏过来，整理时模型会认出来
}

// onlySimplified：只有简体中文才用的字：GB2312 里有、日语的 JIS 里没有。
func onlySimplified(r rune) bool {
	if _, err := japanese.ShiftJIS.NewEncoder().String(string(r)); err == nil {
		return false
	}
	_, err := simplifiedchinese.HZGB2312.NewEncoder().String(string(r))
	return err == nil
}

// trimEdge：选词时顺手带上的标点、括号、空格去掉，中间的不动。
func trimEdge(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) })
}

var (
	enStop = regexp.MustCompile(`[.,:]\s`)
	// 英语的一个词：全是字母，中间可以夹 ' . & -（don't、e.g、R&D、over-provisioned）。enp7s0、/etc/hosts、max_fails 不是。
	enWord = regexp.MustCompile(`^\p{Latin}+(?:['’.&-]\p{Latin}+)*$`)
)

// isWord：是词（短词组也算），不是句子，也不是设备名、路径、命令。
func isWord(lang, s string) bool { return isShort(lang, s) && !oddName(lang, s) }

// oddName：英语里夹着数字、斜杠、下划线的。
func oddName(lang, s string) bool {
	return lang == "en" && slices.ContainsFunc(strings.Fields(trimEdge(s)), func(w string) bool { return !enWord.MatchString(w) })
}

// isShort：长短像个词，里头没有句子标点。
func isShort(lang, s string) bool {
	s = trimEdge(s)
	if s == "" || strings.ContainsAny(s, "\n\r。！？!?；;…") {
		return false
	}
	switch lang {
	case "en":
		return len(strings.Fields(s)) <= maxWordsEn && len(s) <= 60 && !enStop.MatchString(s)
	case "ja":
		return utf8.RuneCountInString(s) <= maxRunesJa && !strings.ContainsAny(s, "、，,")
	}
	return false
}

func cutRunes(s string, n int) (string, bool) {
	if r := []rune(s); len(r) > n {
		return string(r[:n]), true
	}
	return s, false
}

// ---------- 按「/」：记、翻、弹 ----------

// POST /api/zanci/look {text}：小键盘「/」按下来的。马上回，翻译弹通知在后面做，按键那头不用等。
func (z *zanci) handleLook(w http.ResponseWriter, r *http.Request) {
	if host, _, _ := net.SplitHostPort(r.RemoteAddr); !net.ParseIP(host).IsLoopback() {
		fail(w, http.StatusForbidden, "只收本机的") // 会往桌面弹东西
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		fail(w, http.StatusBadRequest, "没有字")
		return
	}
	go z.look(in.Text)
	writeJSON(w, map[string]bool{"ok": true})
}

func (z *zanci) look(text string) {
	text = strings.TrimSpace(text)
	lang := detectLang(text)
	title, note := "", ""
	if isWord(lang, text) {
		text = strings.Join(strings.Fields(trimEdge(text)), " ")
		title = text
	} else {
		cut := false
		if title, cut = cutRunes(strings.Join(strings.Fields(text), " "), 40); cut {
			title += "…"
		}
		note = "太长，没记"
		switch {
		case lang == "zh":
			note = "中文，没记"
		case lang == "":
			note = "没有词，没记"
		case isShort(lang, text): // 选错了，按到设备名、命令上
			note = oddOne + "，没记"
		}
	}
	z.mu.Lock()
	z.seq++
	seq := z.seq
	z.mu.Unlock()
	show := func(body string) {
		z.mu.Lock()
		stale := z.seq != seq
		z.mu.Unlock()
		if !stale { // 翻译慢了，他已经又按了一个：别拿旧的盖新的
			z.pop(title, body)
		}
	}
	if lang == "zh" || lang == "" {
		show(note)
		return
	}
	var l *look
	if note == "" {
		var zh string
		var err error
		if l, zh, err = z.note(text, lang); err != nil {
			note = "没记上（存不了盘）"
			log.Printf("攒词：%v", err)
		} else if zh != "" { // 今天查过了
			show(zh)
			return
		}
	}
	q, _ := cutRunes(text, maxTrans)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	zh, err := z.tr(ctx, q, lang)
	if err != nil {
		log.Printf("攒词：翻译 %q：%v", title, err)
		if note == "" {
			note = "词记下了"
		}
		show("连不上谷歌，没翻出来；" + note)
		return
	}
	if l != nil {
		zh = strings.TrimRight(zh, "。")                  // 一个词它也当一句话翻
		if lang == "en" && strings.EqualFold(zh, text) { // kubelet → kubelet；日语不算，重要、安全 中文就是这么写
			show("谷歌也没翻出来，词记下了")
			return
		}
		z.mu.Lock()
		l.Zh = zh
		if err := z.save(); err != nil {
			log.Printf("攒词：%v", err)
		}
		z.mu.Unlock()
	}
	if note != "" {
		if zh = note + "。" + zh; strings.EqualFold(zh, note+"。"+text) { // 翻出来还是它自己，别念叨两遍
			zh = note
		}
	}
	show(zh)
}

// note：记一笔；同一天同一个词只记一次，记过的把原来那笔和那时翻的中文还回来。
func (z *zanci) note(text, lang string) (*look, string, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	day := today()
	for _, l := range z.d.Looks {
		if l.Day == day && l.Lang == lang && strings.EqualFold(l.Text, text) {
			return l, l.Zh, nil
		}
	}
	l := &look{Day: day, Time: time.Now().Format("15:04"), Text: text, Lang: lang}
	z.d.Looks = append(z.d.Looks, l)
	if err := z.save(); err != nil {
		z.d.Looks = z.d.Looks[:len(z.d.Looks)-1]
		return nil, "", err
	}
	return l, "", nil
}

// translate：谷歌翻译成简体中文。
func translate(ctx context.Context, key, text, lang string) (string, error) {
	if key == "" {
		return "", errors.New(".env 里没有 GOOGLE_TRANSLATE_API_KEY")
	}
	body, _ := json.Marshal(m{"q": text, "source": lang, "target": "zh-CN", "format": "text"})
	var err error
	for try := 0; try < 2; try++ { // 睡醒、换过节点，留着的那条连接多半死了：几秒没回就换条新的再来
		var zh string
		wait := 6 * time.Second
		if try == 1 {
			wait = 15 * time.Second
		}
		c, cancel := context.WithTimeout(ctx, wait)
		zh, err = translateOnce(c, key, body)
		cancel()
		if err == nil {
			return zh, nil
		}
		google.CloseIdleConnections()
	}
	return "", err
}

func translateOnce(ctx context.Context, key string, body []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://translation.googleapis.com/language/translate/v2", strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Goog-Api-Key", key) // 不放在网址里，免得跟着报错进日志
	resp, err := google.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("谷歌翻译 %d：%s", resp.StatusCode, firstLine(string(b)))
	}
	var out struct {
		Data struct {
			Translations []struct {
				Text string `json:"translatedText"`
			} `json:"translations"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &out); err != nil || len(out.Data.Translations) == 0 {
		return "", fmt.Errorf("谷歌翻译回的看不懂：%s", firstLine(string(b)))
	}
	return strings.TrimSpace(out.Data.Translations[0].Text), nil
}

// keepWarm：到谷歌的连接闲几分钟会被对面关掉，隔一会儿碰一下（204，不花字数）。
func keepWarm() {
	for {
		time.Sleep(3 * time.Minute)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://translation.googleapis.com/generate_204", nil)
		if resp, err := google.Do(req); err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		cancel()
	}
}

// popup：桌面通知，一直用同一个通知号，后一条把前一条换掉（各弹各的 GNOME 会排队，后面的半天出不来）。
type popup struct {
	mu sync.Mutex
	id string
	n  int
}

// show：GNOME 平时一条通知只露一行，全屏时还不弹。所以先按「紧急」弹出来（整段展开、全屏也出），
// 马上再按普通的发一遍同一条：四秒后自己收，鼠标停在上面就不收。一行放不下的晚一点再改回普通，多留一会儿好读完。
// 临时的（transient），收了就没了，不留在通知列表里。
func (p *popup) show(title, body string) {
	p.mu.Lock()
	p.n++
	n := p.n
	p.send("critical", title, body)
	p.mu.Unlock()
	if n := utf8.RuneCountInString(body); n > 30 {
		time.Sleep(min(time.Duration(n)*100*time.Millisecond, 12*time.Second))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.n == n { // 这会儿没有新的一条
		p.send("normal", title, body)
	}
}

func (p *popup) send(urgency, title, body string) {
	args := []string{"-a", "攒词", "-u", urgency, "-e", "-p"}
	if p.id != "" {
		args = append(args, "-r", p.id)
	}
	body = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(body) // 正文认标签
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "notify-send", append(args, "--", title, body)...).Output()
	if err != nil {
		log.Printf("攒词：弹不出通知：%v", err)
		return
	}
	if id := strings.TrimSpace(string(out)); id != "" {
		p.id = id
	}
}

// ---------- 夜里自动整理 ----------

// nightly：一分钟看一眼。电脑睡着时钟跟着停，醒来一分钟内补上。
func (z *zanci) nightly() {
	for {
		z.tick(time.Now())
		time.Sleep(time.Minute)
	}
}

// waiting：前一天（和更早）记的、还没整理的。要拿着 z.mu。
func (z *zanci) waiting() []*look {
	var out []*look
	t := today()
	for _, l := range z.d.Looks {
		if !l.Done && l.Day < t {
			out = append(out, l)
		}
	}
	return out
}

func (z *zanci) tick(now time.Time) {
	z.mu.Lock()
	n, wait := len(z.waiting()), now.Before(z.next)
	z.mu.Unlock()
	if n == 0 || wait {
		return
	}
	err := z.sortLooks()
	z.mu.Lock()
	defer z.mu.Unlock()
	if err != nil {
		z.fail++
		z.err, z.next = err.Error(), now.Add(time.Duration(min(z.fail, 10))*time.Minute) // 越试越稀，最多隔十分钟
		log.Printf("攒词：第 %d 回没整理成，%s 再试：%v", z.fail, z.next.Format("15:04"), err)
		return
	}
	z.err, z.fail, z.next = "", 0, time.Time{}
	log.Printf("攒词：整理了 %d 个", n)
}

// sortLooks：把等着的分几拨送去整理，整理完一拨写一拨；哪拨没成，那拨和后面的都还是没整理。
func (z *zanci) sortLooks() error {
	z.run.Lock()
	defer z.run.Unlock()
	z.mu.Lock()
	ls := z.waiting()
	z.mu.Unlock()
	by := map[string][]*look{} // 隔天又记了一回的算一个
	var lines []string
	for _, l := range ls {
		k := strings.ToLower(l.Text)
		if by[k] == nil {
			lines = append(lines, l.Text)
		}
		by[k] = append(by[k], l)
	}
	for len(lines) > 0 {
		n := min(sortChunk, len(lines))
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		raws := make([]raw, n)
		for i, l := range lines[:n] {
			raws[i].Text = l
		}
		items, err := z.organize(ctx, raws)
		cancel()
		if err != nil {
			return err
		}
		var missed []string
		err = z.commit(items, lookedBy, func() {
			for i, line := range lines[:n] {
				for _, l := range by[strings.ToLower(line)] {
					if l.Done = items[i] != nil; l.Done {
						continue
					}
					if l.Missed++; l.Missed == maxMissed { // 不拿去问他：没有候选，他也只能扔
						l.Done = true
						z.add(&item{In: l.Text, Lang: l.Lang, State: stSkip, Why: unclear}, z.d.NoID+1, lookedBy)
					} else if l.Missed < maxMissed {
						missed = append(missed, line)
					}
				}
			}
		})
		if err != nil {
			return err
		}
		if len(missed) > 0 {
			return fmt.Errorf("模型漏了 %d 个：%s", len(missed), strings.Join(missed, "、"))
		}
		lines = lines[n:]
	}
	return nil
}

// add：编个号收进来。同一个词以前也拿不准、他还没点，旧的那条就不要了。要拿着 z.mu。
func (z *zanci) add(it *item, lot int, from string) {
	z.d.NoID++
	it.ID, it.Day, it.Lot, it.From = z.d.NoID, today(), lot, from
	if it.State == stAsk {
		keep := z.d.Items[:0:0]
		for _, x := range z.d.Items {
			if x.State != stAsk || !strings.EqualFold(x.In, it.In) {
				keep = append(keep, x)
			}
		}
		z.d.Items = keep
	}
	z.d.Items = append(z.d.Items, it)
}

// commit：核过的写进卡片，结论记下来。also 在存盘之前跑（标「整理过了」），词表没写成就不跑。
func (z *zanci) commit(items []*item, from string, also func()) error {
	z.mu.Lock()
	defer z.mu.Unlock()
	for _, lang := range []string{"ja", "en"} {
		var in []*item
		for _, it := range items {
			if it != nil && it.State == stIn && it.Lang == lang {
				in = append(in, it)
			}
		}
		if err := z.place(lang, in); err != nil {
			return err
		}
	}
	lot := z.d.NoID + 1
	for _, it := range items {
		if it != nil {
			z.add(it, lot, from)
		}
	}
	if also != nil {
		also()
	}
	return z.save()
}

// ---------- 首页那一块 ----------

func (z *zanci) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/zanci", z.handleList)
	mux.HandleFunc("POST /api/zanci/paste", z.handlePaste)
	mux.HandleFunc("POST /api/zanci/pick", z.handlePick)
	mux.HandleFunc("POST /api/zanci/drop", z.handleDrop)
	mux.HandleFunc("POST /api/zanci/undo", z.handleUndo)
	mux.HandleFunc("POST /api/zanci/look", z.handleLook)
}

// zanciProxy：英语那份的页面转给日语那份进程，两边看到的是同一份。
func zanciProxy(mux *http.ServeMux, base string) error {
	u, err := url.Parse(base)
	if err != nil {
		return err
	}
	p := httputil.NewSingleHostReverseProxy(u)
	p.Transport = &http.Transport{} // 本机的，别走梯子
	p.ErrorLog = log.New(io.Discard, "", 0)
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		fail(w, http.StatusBadGateway, "攒词归日语那份背单词管，它没在跑")
	}
	mux.Handle("GET /api/zanci", p)
	for _, a := range []string{"paste", "pick", "drop", "undo"} {
		mux.Handle("POST /api/zanci/"+a, p)
	}
	return nil
}

type gotOut struct {
	*item
	Started bool `json:"started,omitempty"` // 已经开始背了，撤不了
}

// GET /api/zanci：拿不准的、今天按「/」记的、今天收进去的、今天没收的、还等着整理的。
func (z *zanci) handleList(w http.ResponseWriter, r *http.Request) {
	st := map[string]map[string]*wordState{"ja": z.jaState(), "en": z.enWords()}
	z.mu.Lock()
	defer z.mu.Unlock()
	t := today()
	out := struct {
		Looks []*look  `json:"looks"`
		Asks  []*item  `json:"asks"`
		Got   []gotOut `json:"got"`
		Skips []*item  `json:"skips"`
		Wait  int      `json:"wait"`
		Err   string   `json:"err,omitempty"`
		Retry string   `json:"retry,omitempty"`
	}{Looks: []*look{}, Asks: []*item{}, Got: []gotOut{}, Skips: []*item{}, Wait: len(z.waiting()), Err: z.err}
	if z.err != "" {
		out.Retry = z.next.Format("15:04")
	}
	for i := len(z.d.Looks) - 1; i >= 0; i-- { // 新的在前
		if l := z.d.Looks[i]; l.Day == t {
			out.Looks = append(out.Looks, l)
		}
	}
	items := slices.Clone(z.d.Items) // 新的一拨在前，一拨里头照原来的先后
	slices.SortStableFunc(items, func(a, b *item) int { return b.Lot - a.Lot })
	for _, it := range items {
		switch {
		case it.State == stAsk:
			out.Asks = append(out.Asks, it)
		case it.Day != t:
		case it.State == stIn:
			out.Got = append(out.Got, gotOut{it, st[it.Lang][it.Card] != nil})
		case it.State == stSkip && it.Lang != "zh": // 中文本来就不记，不提
			out.Skips = append(out.Skips, it)
		}
	}
	writeJSON(w, out)
}

// POST /api/zanci/paste {text}：一坨贴进来，当场整理、当场进。
func (z *zanci) handlePaste(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	in.Text = strings.TrimSpace(in.Text)
	if in.Text == "" {
		fail(w, http.StatusBadRequest, "框里没有字")
		return
	}
	if n := utf8.RuneCountInString(in.Text); n > maxPaste {
		fail(w, http.StatusBadRequest, fmt.Sprintf("一共 %d 字，一回最多 %d 字，分几回贴", n, maxPaste))
		return
	}
	z.run.Lock()
	defer z.run.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute) // 页面关了也接着干完
	defer cancel()
	items, err := z.sortPasted(ctx, in.Text)
	if err == nil {
		err = z.commit(items, pastedBy, nil)
	}
	if err != nil {
		log.Printf("攒词：贴的没收进去：%v", err)
		fail(w, http.StatusBadGateway, "没收进去："+err.Error())
		return
	}
	n := map[string]int{}
	for _, it := range items {
		if it.Lang != "zh" {
			n[it.State]++
		}
	}
	log.Printf("攒词：贴的收了 %d 个，拿不准 %d 个，没收 %d 个", n[stIn], n[stAsk], n[stSkip])
	writeJSON(w, n)
}

// one：找一条，状态得是 want。要拿着 z.mu。
func (z *zanci) one(w http.ResponseWriter, id int, want string) *item {
	for _, it := range z.d.Items {
		if it.ID == id && it.State == want {
			return it
		}
	}
	fail(w, http.StatusConflict, "这条已经处理过了，刷新一下")
	return nil
}

// POST /api/zanci/pick {id, n}：拿不准的，他点了第 n 个候选。
func (z *zanci) handlePick(w http.ResponseWriter, r *http.Request) {
	var in struct{ ID, N int }
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	it := z.one(w, in.ID, stAsk)
	if it == nil {
		return
	}
	if in.N < 0 || in.N >= len(it.Cards) {
		fail(w, http.StatusBadRequest, "没有第 "+strconv.Itoa(in.N+1)+" 个候选")
		return
	}
	was := *it
	z.d.NoID++ // 点进去的单算一拨，排在最前面
	it.State, it.Why, it.Day, it.Lot, it.Cards = stIn, "", today(), z.d.NoID, it.Cards[in.N:in.N+1]
	err := z.place(it.Lang, []*item{it})
	if err == nil {
		err = z.save()
	}
	if err != nil {
		*it = was
		fail(w, http.StatusInternalServerError, "没进去："+err.Error())
		return
	}
	writeJSON(w, it)
}

// POST /api/zanci/drop {id}：拿不准的，扔了。
func (z *zanci) handleDrop(w http.ResponseWriter, r *http.Request) {
	var in struct{ ID int }
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	it := z.one(w, in.ID, stAsk)
	if it == nil {
		return
	}
	it.State, it.Day = stGone, today()
	if err := z.save(); err != nil {
		it.State = stAsk
		fail(w, http.StatusInternalServerError, "存不上："+err.Error())
		return
	}
	writeJSON(w, it)
}

// POST /api/zanci/undo {id}：收进去的撤掉，卡片从词表里拿走。已经开始背的不撤。
func (z *zanci) handleUndo(w http.ResponseWriter, r *http.Request) {
	var in struct{ ID int }
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	it := z.one(w, in.ID, stIn)
	if it == nil {
		return
	}
	if z.words(it.Lang)[it.Card] != nil {
		fail(w, http.StatusConflict, "「"+it.Cards[0].Ja+"」已经开始背了，撤不了")
		return
	}
	if err := z.unplace(it); err != nil {
		fail(w, http.StatusInternalServerError, "没撤掉："+err.Error())
		return
	}
	it.State = stGone
	if err := z.save(); err != nil {
		log.Printf("攒词：%v", err) // 词表里已经拿掉了，这边没存上，再点一次就好
	}
	writeJSON(w, it)
}
