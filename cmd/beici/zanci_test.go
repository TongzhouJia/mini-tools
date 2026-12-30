package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------- 假的试验田：两门词表、一个听话的模型 ----------

type field struct {
	t     *testing.T
	s     *server
	z     *zanci
	model map[string]aiItem   // 他记的 → 模型怎么回
	paste []raw               // 贴一坨时模型拆出来的
	yomi  map[string][]string // 核读音时大模型怎么说
	down  error               // 不是空的就当网断了
	mu    sync.Mutex
	asked []string // 问过整理的每一条
	pops  []string // 弹过的通知
}

const jaHead = "\ufeff序号,份,日文,假名,中文,来源,类别\n"

func newField(t *testing.T) *field {
	t.Helper()
	l, d := *lang, *fakeDay
	t.Cleanup(func() { *lang, *fakeDay = l, d })
	*lang, *fakeDay = "ja", "2026-12-23"
	root := t.TempDir()
	ja, en := filepath.Join(root, "日语/词句/按份拆分"), filepath.Join(root, "英语/词句/按份拆分")
	write := func(p, s string) {
		t.Helper()
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o664); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(ja, "001.csv"), jaHead+"1,1,窓,まど,窗,必会,汉字词\n2,1,変更,へんこう,变更,必会,汉字词\n3,1,傘,かさ,伞,必会,汉字词\n")
	write(filepath.Join(ja, "002.csv"), jaHead+"4,2,力強い,ちからづよい,强有力,必会,和语\n5,2,指示,しじ,指示,必会,汉字词\n")
	write(filepath.Join(ja, "003.csv"), jaHead+"6,3,成長,せいちょう,成长,必会,汉字词\n")
	write(filepath.Join(ja, insertName), jaHead+"s001,2,消します,けします,关掉（灯、电视）；消掉,生词积累,生词\n")
	write(filepath.Join(root, "日语/生词积累.csv"), "\ufeff日文,假名,中文\n消します,けします,关掉（灯、电视）；消掉\n言います,いいます,\"说（「……」と言いました＝说了\"\"……\"\"）\"\n")
	head := "\ufeff序号,份,英文,变化,中文,来源\n"
	write(filepath.Join(en, "001.csv"), head+"e1,1,point,,意义,4626\ne2,1,imagine,,想象,4626\n")
	write(filepath.Join(en, "002.csv"), head+"e3,2,redundancy,,冗余、多余的部分,4626\ne4,2,withdraw,\"withdrew, withdrawn\",取钱；撤回,4626\n")
	write(filepath.Join(root, "beici-en/state.json"), `{"words":{"e1":{"status":"known","level":0,"first":"2026-12-22"}}}`)

	learn := startLearning("2026-12-20")
	s := &server{dir: ja, data: filepath.Join(root, "beici"), days: map[string]*dayStat{},
		state: map[string]*wordState{"1": {Status: stKnown, First: "2026-12-20"}, "2": &learn, "3": {Status: stDone, First: "2026-11-20"}}}
	os.MkdirAll(s.data, 0o755)
	f := &field{t: t, s: s, model: map[string]aiItem{}, yomi: map[string][]string{}}
	z, err := newZanci(s, en, filepath.Join(root, "beici-en"))
	if err != nil {
		t.Fatal(err)
	}
	f.z = z
	f.fake(z)
	return f
}

var numbering = regexp.MustCompile(`(?m)^\d+\. (.*)$`)

func (f *field) fake(z *zanci) {
	z.ai = func(_ context.Context, model, prompt string, _ m, out any) error {
		if f.down != nil {
			return f.down
		}
		var got any
		if model == yomiModel {
			ks := [][]string{}
			for _, l := range numbering.FindAllStringSubmatch(strings.TrimPrefix(prompt, yomiPrompt), -1) {
				k := f.yomi[l[1]]
				for _, x := range known {
					if x[0] == l[1] {
						k = []string{x[1]}
					}
				}
				ks = append(ks, k)
			}
			got = ks
		} else if strings.HasPrefix(prompt, splitPrompt) {
			var ws []m
			for _, r := range f.paste {
				ws = append(ws, m{"w": r.Text, "zh": r.Note})
			}
			got = []m{{"n": 1, "words": ws}}
		} else {
			items := []aiItem{}
			for _, l := range numbering.FindAllStringSubmatch(strings.TrimPrefix(prompt, sortPrompt), -1) {
				f.mu.Lock()
				f.asked = append(f.asked, l[1])
				f.mu.Unlock()
				w, _, _ := strings.Cut(l[1], "（他注的：")
				if a, ok := f.model[w]; ok {
					a.In = w
					items = append(items, a)
				}
			}
			got = items
		}
		b, _ := json.Marshal(got)
		return json.Unmarshal(b, out)
	}
	z.tr = func(_ context.Context, text, lang string) (string, error) {
		if f.down != nil {
			return "", f.down
		}
		return "译" + lang + ":" + text, nil
	}
	z.pop = func(title, body string) { f.pops = append(f.pops, title+"｜"+body) }
}

func en1(base, forms, zh string) aiItem {
	return aiItem{Lang: "en", Sure: true, Cards: []aiCard{{Base: base, Verb: "无", Forms: forms, Zh: zh}}}
}

func ja1(base, kana, verb, zh string) aiItem {
	return aiItem{Lang: "ja", Sure: true, Cards: []aiCard{{Base: base, Kana: kana, Verb: verb, Zh: zh}}}
}

func (f *field) read(p string) string {
	f.t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

func (f *field) jaInsert() string { return f.read(filepath.Join(f.z.jaDir, insertName)) }
func (f *field) enInsert() string { return f.read(filepath.Join(f.z.enDir, insertName)) }

// call：打一下接口，要的是 200 就把回的解到 out 里。
func (f *field) call(h http.HandlerFunc, body string, code int, out any) string {
	f.t.Helper()
	rec, method := httptest.NewRecorder(), "POST"
	if body == "" {
		method = "GET"
	}
	h(rec, httptest.NewRequest(method, "/", strings.NewReader(body)))
	if rec.Code != code {
		f.t.Fatalf("%s → %d，要 %d：%s", body, rec.Code, code, rec.Body)
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			f.t.Fatal(err)
		}
	}
	return rec.Body.String()
}

type listed struct {
	Looks []look
	Asks  []item
	Got   []struct {
		item
		Started bool
	}
	Skips []item
	Wait  int
	Err   string
}

func (f *field) list() (l listed) {
	f.t.Helper()
	f.call(f.z.handleList, "", 200, &l)
	return l
}

func (f *field) states() string {
	var out []string
	for _, it := range f.z.d.Items {
		out = append(out, it.In+"="+it.State)
	}
	return strings.Join(out, " ")
}

// ---------- 哪门、长短 ----------

func TestZanciLangAndLength(t *testing.T) {
	for s, want := range map[string]string{
		"mitigated": "en", "be supposed to": "en", "減らしました": "ja", "接続": "ja", "メール": "ja", "変更": "ja",
		"我们今天去": "zh", "说明": "zh", "关系，很好": "zh", "1234 →": "", "ITエンジニア": "ja", "a long English line with 一个 word": "en",
	} {
		if got := detectLang(s); got != want {
			t.Errorf("%s 判成 %q，要 %q", s, got, want)
		}
	}
	for _, c := range []struct {
		lang, s string
		want    bool
	}{
		{"en", "mitigated", true}, {"en", "“connectivity,”", true}, {"en", "be fed up with", true}, {"en", "over-provisioned", true},
		{"en", "it is up to you", false}, {"en", "Stop. Go", false}, {"en", "router\nswitch", false}, {"en", "Really? Yes", false}, {"en", "...", false},
		{"en", "cloud-init enp7s0", false}, {"en", "/etc/hosts", false}, {"en", "max_fails", false}, {"en", "node01", false}, {"en", "R&D", true}, {"en", "don't", true},
		{"ja", "減らしました", true}, {"ja", "「差し支えなければ」", true}, {"ja", "お世話になっております。", true}, {"ja", "確認していただけますでしょうか", false},
		{"ja", "はい、分かりました", false}, {"ja", "行く。来る", false}, {"zh", "你好", false}, {"", "12", false},
	} {
		if got := isWord(c.lang, c.s); got != c.want {
			t.Errorf("%q 算词=%v，要 %v", c.s, got, c.want)
		}
	}
}

// ---------- 按「/」：记、弹、去重 ----------

func TestZanciLook(t *testing.T) {
	f := newField(t)
	f.z.look(" mitigated, ")
	f.z.look("Mitigated") // 同一天同一个词只记一次，也不再花钱翻
	f.z.look("変更されました")
	long := "The proposed solution mitigates the risk of a single point of failure."
	f.z.look(long)
	f.z.look("我们今天去吃饭")
	f.z.look("cloud-init enp7s0") // 做 Linux 时按错了
	want := []string{"mitigated｜译en:mitigated", "Mitigated｜译en:mitigated", "変更されました｜译ja:変更されました",
		"The proposed solution mitigates the risk…｜太长，没记。译en:" + long, "我们今天去吃饭｜中文，没记",
		"cloud-init enp7s0｜不像词，没记。译en:cloud-init enp7s0"}
	if strings.Join(f.pops, "\n") != strings.Join(want, "\n") {
		t.Fatalf("弹的不对：\n%s", strings.Join(f.pops, "\n"))
	}
	if l := f.list(); len(l.Looks) != 2 || l.Looks[0].Text != "変更されました" || l.Looks[1].Text != "mitigated" || l.Looks[1].Zh != "译en:mitigated" || l.Wait != 0 {
		t.Fatalf("该记两个、新的在前：%+v", l)
	}
	f.down = errors.New("断网")
	f.z.look("throughput")
	if got := f.pops[len(f.pops)-1]; got != "throughput｜连不上谷歌，没翻出来；词记下了" {
		t.Fatalf("断网该说一声：%s", got)
	}
	f.down = nil
	f.z.look("throughput") // 网通了再按一下：补上中文，不多记一笔
	if l := f.list(); len(l.Looks) != 3 || l.Looks[0].Zh != "译en:throughput" {
		t.Fatalf("再按一下该补上中文：%+v", l.Looks)
	}
	tr := f.z.tr
	f.z.tr = func(_ context.Context, text, _ string) (string, error) { return text, nil }
	f.z.look("kubelet") // 翻出来还是它自己
	if got := f.pops[len(f.pops)-1]; got != "kubelet｜谷歌也没翻出来，词记下了" || f.list().Looks[0].Zh != "" {
		t.Fatalf("没翻出来该说一声：%s", got)
	}
	f.z.look("eth0")
	if got := f.pops[len(f.pops)-1]; got != "eth0｜不像词，没记" {
		t.Fatalf("翻出来还是它自己，不用念叨两遍：%s", got)
	}
	f.z.look("重要") // 日语跟中文一个写法的，不是没翻出来
	if got := f.pops[len(f.pops)-1]; got != "重要｜重要" {
		t.Fatalf("重要 就是 重要：%s", got)
	}
	f.z.tr = tr
	*fakeDay = "2026-12-24"
	f.z.look("mitigated") // 换了一天，又是新的一笔
	if l := f.list(); len(l.Looks) != 1 || l.Wait != 5 {
		t.Fatalf("第二天：今天 1 个、等着整理 5 个，得到 %d、%d", len(l.Looks), l.Wait)
	}
	again, err := newZanci(f.s, f.z.enDir, filepath.Dir(f.z.enState)) // 重启还在
	if err != nil || len(again.d.Looks) != 6 {
		t.Fatalf("重启丢了：%v %+v", err, again)
	}
}

// 翻译慢的那个晚到了，不能盖掉后来按的。
func TestZanciStaleLook(t *testing.T) {
	f := newField(t)
	slow := make(chan bool)
	f.z.tr = func(_ context.Context, text, _ string) (string, error) {
		if text == "slow" {
			<-slow
		}
		return "译" + text, nil
	}
	done := make(chan bool)
	go func() { f.z.look("slow"); done <- true }()
	for { // 等它记上了再按下一个
		f.z.mu.Lock()
		n := len(f.z.d.Looks)
		f.z.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	f.z.look("fast")
	slow <- true
	<-done
	if strings.Join(f.pops, " ") != "fast｜译fast" {
		t.Fatalf("旧的盖掉了新的：%v", f.pops)
	}
	if l := f.list(); l.Looks[1].Zh != "译slow" {
		t.Fatalf("晚到的翻译也该记上：%+v", l.Looks)
	}
}

func TestZanciLookOnlyLocal(t *testing.T) {
	f := newField(t)
	r := httptest.NewRequest("POST", "/api/zanci/look", strings.NewReader(`{"text":"word"}`)) // 192.0.2.1
	rec := httptest.NewRecorder()
	f.z.handleLook(rec, r)
	if rec.Code != 403 || len(f.z.d.Looks) != 0 {
		t.Fatalf("别的机器来的该挡：%d", rec.Code)
	}
}

// 通知：先紧急后普通，一直用同一个号；尖括号这些转义。
func TestZanciPopup(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	sh := "#!/bin/sh\necho \"$*\" >> " + log + "\necho 7\n"
	if err := os.WriteFile(filepath.Join(dir, "notify-send"), []byte(sh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	p := &popup{}
	p.show("a<b", "x & <y>")
	b, _ := os.ReadFile(log)
	want := "-a 攒词 -u critical -e -p -- a<b x &amp; &lt;y&gt;\n-a 攒词 -u normal -e -p -r 7 -- a<b x &amp; &lt;y&gt;\n"
	if string(b) != want {
		t.Fatalf("弹得不对：\n%s", b)
	}
}

// ---------- 过了 4 点自动整理：进卡片、排最前、没成再试 ----------

func TestZanciNightly(t *testing.T) {
	f := newField(t)
	f.model = map[string]aiItem{
		"減らしました":       ja1("減らす", "へらす", "五段", "减少"),
		"redundancies": en1("redundancy", "复数 redundancies", "多余"),
		"throughput":   en1("throughput", "", "吞吐量"),
	}
	f.yomi = map[string][]string{"減らします": {"へらします"}}
	f.z.look("減らしました")
	f.z.look("redundancies")
	f.z.look("throughput")
	now := time.Date(2026, 12, 23, 23, 0, 0, 0, time.Local)
	f.z.tick(now)
	if len(f.asked) != 0 {
		t.Fatal("当天的不该整理")
	}

	*fakeDay = "2026-12-24"
	f.down = errors.New("梯子没通")
	f.z.tick(now)
	if l := f.list(); l.Wait != 3 || l.Err != "梯子没通" || len(f.z.d.Items) != 0 {
		t.Fatalf("没成功的不能标成整理过了：%+v", l)
	}
	if _, err := os.Stat(filepath.Join(f.z.enDir, insertName)); err == nil {
		t.Fatal("没整理成就动了词表")
	}
	f.down = nil
	f.z.tick(now.Add(30 * time.Second)) // 还没到再试的时候
	if len(f.asked) != 0 {
		t.Fatal("歇够一分钟再试")
	}
	f.z.tick(now.Add(2 * time.Minute))
	l := f.list()
	if l.Wait != 0 || l.Err != "" || len(l.Got) != 3 {
		t.Fatalf("再试该成：%+v", l)
	}
	f.z.tick(now.Add(3 * time.Minute))
	if len(f.asked) != 3 {
		t.Fatalf("整理过的又送了一遍：%v", f.asked)
	}

	if want := "\ns002,2,減らします,へらします,减少,攒词,生词\n"; !strings.HasSuffix(f.jaInsert(), want) {
		t.Fatalf("日语该接着编号、写ます形、放第 2 课：%s", f.jaInsert())
	}
	if got := f.read(f.z.notebook()); !strings.HasSuffix(got, "\n減らします,へらします,减少\n") {
		t.Fatalf("生词积累也该记一份：%s", got)
	}
	// 英语：正背的词表里有 redundancy，中文用那边写好的；规则的复数不写
	want := "\ufeff序号,份,英文,变化,中文,来源\ns001,1,redundancy,,冗余、多余的部分,攒词\ns002,1,throughput,,吞吐量,攒词\n"
	if f.enInsert() != want {
		t.Fatalf("英语该照英语的表头建：\n%s", f.enInsert())
	}
}

// 分两拨送：第二拨断了，头一拨算数，第二拨下回再送，不会重复进。
func TestZanciPartialRetry(t *testing.T) {
	f := newField(t)
	for i := 0; i < sortChunk+5; i++ {
		w := "word" + strings.Repeat("a", i+1)
		f.model[w] = en1(w, "", "意思")
		f.z.look(w)
	}
	*fakeDay = "2026-12-24"
	ai, n := f.z.ai, 0
	f.z.ai = func(ctx context.Context, model, prompt string, sc m, out any) error {
		if n++; n == 2 {
			return errors.New("断了")
		}
		return ai(ctx, model, prompt, sc, out)
	}
	now := time.Now()
	f.z.tick(now)
	if l := f.list(); l.Wait != 5 {
		t.Fatalf("头一拨算数，还等着 5 个，得到 %d", l.Wait)
	}
	f.z.tick(now.Add(2 * time.Minute))
	if l := f.list(); l.Wait != 0 || len(l.Asks) != sortChunk+5 { // 编的词查不到，都等他点
		t.Fatalf("第二拨该补上：等 %d、拿不准 %d", l.Wait, len(l.Asks))
	}
}

// 模型漏了一个：别的照进，漏的再送；几回都漏就不要了，当天提一句，不摆在最上面等他扔。
func TestZanciMissed(t *testing.T) {
	f := newField(t)
	f.model["throughput"] = en1("throughput", "", "吞吐量")
	f.z.look("throughput")
	f.z.look("ghost")
	*fakeDay = "2026-12-24"
	now := time.Now()
	for i := 0; i < maxMissed+2; i++ {
		f.z.tick(now.Add(time.Duration(i) * time.Hour))
	}
	if l := f.list(); l.Wait != 0 || len(l.Got) != 1 || len(l.Asks) != 0 || len(l.Skips) != 1 || l.Skips[0].In != "ghost" {
		t.Fatalf("throughput 进、ghost 不要：%+v", l)
	}
	if strings.Join(f.asked, " ") != "throughput ghost"+strings.Repeat(" ghost", maxMissed-1) {
		t.Fatalf("漏的该只送 %d 回：%v", maxMissed, f.asked)
	}
}

// 换日：4 点前按的算前一天，一过 4 点就等着整理。
func TestZanciDayRollsOverAt4am(t *testing.T) {
	f := newField(t)
	loc := time.FixedZone("CST", 8*3600)
	*fakeDay = studyDay(time.Date(2026, 12, 24, 3, 30, 0, 0, loc))
	f.z.look("late")
	if f.z.d.Looks[0].Day != "2026-12-23" || len(f.z.waiting()) != 0 {
		t.Fatalf("凌晨 3:30 按的算 23 号的：%+v", f.z.d.Looks[0])
	}
	*fakeDay = studyDay(time.Date(2026, 12, 24, 4, 0, 0, 0, loc))
	if len(f.z.waiting()) != 1 {
		t.Fatal("一过 4 点就该整理了")
	}
}

// 排在最前：日语在那一课的头里，别的词次序不变；一课最多多塞 10 个，多的往后几课。
func TestZanciGoesFirst(t *testing.T) {
	f := newField(t)
	var items []*item
	for i := 0; i < 23; i++ {
		w := "カ" + strings.Repeat("ア", i+1)
		items = append(items, &item{In: w, Lang: "ja", State: stIn, Cards: []cand{{Ja: w, Side: w, Zh: "意思"}}})
	}
	if err := f.z.commit(items, pastedBy, nil); err != nil {
		t.Fatal(err)
	}
	words, _ := f.s.words()
	per := map[int]string{}
	for _, w := range words {
		c := "."
		if w.Caught {
			c = "攒"
		}
		per[w.Part] += c
	}
	ten := strings.Repeat("攒", 10)
	if per[1] != "..." || per[2] != ten+"..." || per[3] != ten+"." || per[4] != "攒攒攒" {
		t.Fatalf("该是第 2、3 课各 10 个在头里，剩 3 个放下一课：%v", per)
	}
	var L struct {
		Part  int
		Words []word
	}
	f.call(f.s.handleLesson, "", 200, &L)
	if L.Part != 2 || len(L.Words) != 13 || L.Words[0].Ja != "カア" || L.Words[9].Ja != "カ"+strings.Repeat("ア", 10) || L.Words[10].Ja != "力強い" {
		t.Fatalf("下一课头里该是攒的、照攒的先后：%+v", L)
	}
	var H struct {
		Total int
		Next  nextLesson
	}
	f.call(f.s.handleHome, "", 200, &H)
	if H.Next.Caught != 10 || H.Next.Left != 13 || H.Total != 7 { // 攒来的不占号
		t.Fatalf("首页该说头 10 个是攒的：%+v", H)
	}
}

// 英语不按课：攒来的全在最前面；别的词排第几不变，「从第几个接着」不会被挤歪。
func TestZanciGoesFirstEnglish(t *testing.T) {
	f := newField(t)
	it := func(w string) *item {
		return &item{In: w, Lang: "en", State: stIn, Cards: []cand{{Ja: w, Zh: "意思"}}}
	}
	if err := f.z.commit([]*item{it("throughput"), it("bandwidth")}, pastedBy, nil); err != nil {
		t.Fatal(err)
	}
	*lang = "en"
	s := &server{dir: f.z.enDir, data: t.TempDir(), state: f.z.enWords(), days: map[string]*dayStat{}, from: 4}
	var L struct{ Words []word }
	f.call(s.handleLesson, "", 200, &L)
	got := ""
	for _, w := range L.Words {
		got += fmt.Sprintf("%s%d ", w.Ja, w.No)
	}
	if got != "throughput0 bandwidth0 withdraw4 imagine2 redundancy3 " {
		t.Fatalf("次序不对：%s", got)
	}
	var H struct {
		Total int
		Next  nextLesson
	}
	f.call(s.handleHome, "", 200, &H)
	if H.Next.Caught != 2 || H.Next.No != 4 || H.Total != 4 {
		t.Fatalf("首页：攒的 2 个、从第 4 个接着、一共 4 个：%+v", H)
	}
	f.call(s.handleFrom, `{"no":5}`, 400, nil)
}

// 已经在背的跳过；完全会、毕业了又来查的当新卡再进；排着队的不重复进。
func TestZanciAlreadyIn(t *testing.T) {
	f := newField(t)
	f.model = map[string]aiItem{
		"変更されました":    ja1("変更する", "へんこうする", "サ変", "变更"), // 「変更」在背
		"窓を":         ja1("窓", "まど", "无", "窗"),          // 标过完全会
		"傘が":         ja1("傘", "かさ", "无", "伞"),          // 毕业了
		"指示":         ja1("指示", "しじ", "无", "指示"),        // 就在下一课
		"成長":         ja1("成長", "せいちょう", "无", "成长"),     // 后面课里还没学到
		"points":     en1("point", "", "点"),             // 标过会
		"throughput": en1("throughput", "", "吞吐量"),
	}
	f.yomi["変更します"] = []string{"へんこうします"}
	for _, w := range []string{"変更されました", "窓を", "傘が", "指示", "成長", "points", "throughput"} {
		f.z.look(w)
	}
	*fakeDay = "2026-12-24"
	f.z.tick(time.Now())
	if got := f.states(); got != "変更されました=skip 窓を=in 傘が=in 指示=skip 成長=in points=in throughput=in" {
		t.Fatalf("%s", got)
	}
	if l := f.list(); l.Skips[0].Why != "已经在背" || l.Skips[1].Why != "已经排在前面了" {
		t.Fatalf("没收的要说为啥：%+v", l.Skips)
	}
	f.z.look("throughput") // 第二天又查：卡片还没翻到，已经排着了
	f.z.look("窓を")
	*fakeDay = "2026-12-25"
	f.z.tick(time.Now())
	if got := f.states(); !strings.HasSuffix(got, "throughput=skip 窓を=skip") {
		t.Fatalf("排着队的不该再进：%s", got)
	}
	if n := strings.Count(f.jaInsert(), "窓"); n != 1 {
		t.Fatalf("窓 进了 %d 回", n)
	}
}

// ---------- 核 ----------

func TestMasuForms(t *testing.T) {
	for _, c := range [][4]string{
		{"減らす", "へらす", "五段", "減らします へらします"}, {"行う", "おこなう", "五段", "行います おこないます"}, {"帰る", "かえる", "五段", "帰ります かえります"},
		{"食べる", "たべる", "一段", "食べます たべます"}, {"変更する", "へんこうする", "サ変", "変更します へんこうします"}, {"存ずる", "ぞんずる", "サ変", "存じます ぞんじます"},
		{"来る", "くる", "カ変", "来ます きます"}, {"いらっしゃる", "いらっしゃる", "五段", "いらっしゃいます いらっしゃいます"},
		{"行われる", "おこなわれる", "五段", "行われます おこなわれます"}, // 模型标错类别的两种
		{"分かる", "わかる", "一段", "分かります わかります"},
		{"励ます", "はげます", "五段", "励まします はげまします"}, {"覚ます", "さます", "五段", "覚まします さまします"}, {"だます", "だます", "五段", "だまします だまします"}, // 辞书形就拿 ます 收尾的
		{"行きます", "いきます", "五段", "行きます いきます"}, {"見ます", "みます", "一段", "見ます みます"}, // 模型直接给了ます形的
	} {
		b, k := toMasu(c[0], c[1], c[2])
		if got := b + " " + k; got != c[3] {
			t.Errorf("%s（%s）→ %s，要 %s", c[0], c[2], got, c[3])
		}
	}
	if masu("静か", "五段") != "" || masu("減らす", "一段") != "" {
		t.Error("词尾不对的该说变不了")
	}
	// 跟背单词自己那张对照表比：四百多个辞书形，变出来一个都不能错
	for id, f := range masuForms {
		if !strings.HasSuffix(f.ja, "ます") || strings.Contains(f.orig, "/") {
			continue
		}
		verb := "五段"
		switch o := f.orig; {
		case strings.HasSuffix(o, "する") || strings.HasSuffix(o, "ずる"):
			verb = "サ変"
		case strings.TrimSuffix(o, "る") == strings.TrimSuffix(f.ja, "ます"):
			verb = "一段"
		}
		if got := masu(f.orig, verb); got != f.ja {
			t.Errorf("%s %s（%s）→ %s，对照表是 %s", id, f.orig, verb, got, f.ja)
		}
	}
}

func TestKanaFits(t *testing.T) {
	for _, c := range []struct {
		ja, kana string
		want     bool
	}{
		{"開きます", "あきます", true}, {"開きます", "ひらきます", true}, {"開きます", "あきま", false}, {"減らします", "減らします", false},
		{"亡くなります", "なくなりますと", false}, {"引き継ぎ", "ひきつぎ", true}, {"引き継ぎ", "ひつぎ", false}, {"お茶", "ちゃ", false},
		{"一ヶ月", "いっかげつ", true}, {"ITエンジニア", "アイティーエンジニア", true}, {"メール", "メール", true}, {"手紙", "", false}, {"手紙", "letter", false},
	} {
		if got := kanaFits(c.ja, c.kana); got != c.want {
			t.Errorf("%s 念 %s：%v，要 %v", c.ja, c.kana, got, c.want)
		}
	}
	for id, f := range masuForms { // 现成的四百多对，不能把对的判成错的
		if f.kana != "" && !strings.ContainsAny(f.ja, "/～") && !kanaFits(f.ja, f.kana) {
			t.Errorf("%s %s 念 %s 判成了对不上", id, f.ja, f.kana)
		}
	}
}

// 读音：大模型两回都说是另一个念法才换；它胡说的（对不上日文、对照词答错）不听。
func TestCheckKana(t *testing.T) {
	f := newField(t)
	say := func(ja, kana string, said ...string) string {
		t.Helper()
		f.yomi = map[string][]string{ja: said}
		c := &cand{Ja: ja, Side: kana}
		if err := f.z.checkKana(context.Background(), []*cand{c}); err != nil {
			t.Fatal(err)
		}
		return c.Side
	}
	if got := say("弊社", "へしゃ", "へいしゃ"); got != "へいしゃ" {
		t.Errorf("弊社 该改成 へいしゃ，得到 %s", got)
	}
	if got := say("開きます", "あきます", "ひらきます", "あきます"); got != "あきます" {
		t.Errorf("两种念法都行的不该动，得到 %s", got)
	}
	if got := say("譲ります", "ゆずります", "げげもち"); got != "ゆずります" {
		t.Errorf("它胡说的不听，得到 %s", got)
	}
	if got := say("訴えます", "う訴えます", "うったえます"); got != "うったえます" {
		t.Errorf("小模型读音里混了汉字，该换掉，得到 %s", got)
	}
	if got := say("訴えます", "う訴えます", "???"); got != "" {
		t.Errorf("两边都不对的该空着，得到 %s", got)
	}
	n := 0
	ai := f.z.ai
	f.z.ai = func(ctx context.Context, model, prompt string, sc m, out any) error { // 头一回说错、第二回改口
		if n++; n == 1 {
			f.yomi = map[string][]string{"解きます": {"ほどきます"}}
		} else {
			f.yomi = map[string][]string{"解きます": {"ときます", "ほどきます"}}
		}
		return ai(ctx, model, prompt, sc, out)
	}
	if got := say("解きます", "ときます"); got != "ときます" {
		t.Errorf("第二回对上了就不该换，得到 %s", got)
	}
}

func TestEnglishChecks(t *testing.T) {
	if len(irregular) < 140 || irregular["withdraw"] != [2]string{"withdrew", "withdrawn"} {
		t.Fatalf("不规则动词表没读全：%d 个", len(irregular))
	}
	for _, c := range [][3]string{
		{"mitigate", "mitigated, mitigated", ""}, {"leave", "left, left", "left, left"}, {"redundancy", "复数 redundancies", ""}, {"mouse", "复数 mice", "复数 mice"},
		{"organize", "英式 organise", "英式 organise"}, {"organize", "英式 organised", ""}, {"receive", "英式 receive", ""}, {"figure out", "figured out, figured out", ""},
		{"take over", "took over, taken over", "took over, taken over"}, {"stop", "stopped, stopped", ""}, {"species", "复数 species", "复数 species"}, {"good", "better", ""},
		{"redundancy", "redundancy, redundancies", ""}, {"leaf", "leaf, leaves", "复数 leaves"}, {"leave", "leave, leaves", "left, left"}, {"leave", "", ""},
		{"lie", "lay, lain", "lay, lain"}, {"look into", "looked into, looked into", ""}, {"study", "studied, studied", ""}, {"swim", "swimming, swam", "swam, swum"},
	} {
		if got := tidyForms(c[0], c[1]); got != c[2] {
			t.Errorf("%s 的变化 %q → %q，要 %q", c[0], c[1], got, c[2])
		}
	}
	for _, c := range []struct {
		in, base, forms string
		want            bool
	}{
		{"mitigated", "mitigate", "", true}, {"Redundancies", "redundancy", "", true}, {"figured out", "figure out", "", true}, {"was supposed to", "be supposed to", "", true},
		{"fed up with", "be fed up with", "", true}, {"went", "go", "went, gone", true}, {"lying", "lie", "lay, lain", true}, {"organised", "organize", "英式 organise", true},
		{"over-provisioned", "over-provision", "", true}, {"stopped", "stop", "", true}, {"running", "run", "ran, run", true}, {"recieve", "receive", "", false},
		{"throughput", "through", "", false}, {"bandwith", "bandwidth", "", false}, {"leaves", "leaf", "复数 leaves", true}, {"DHCP", "DHCP", "", true},
	} {
		if got := enRelated(c.in, c.base, c.forms); got != c.want {
			t.Errorf("%s ← %s：%v，要 %v", c.base, c.in, got, c.want)
		}
	}
}

// 英语一张卡：正背的词表里有就用那边写好的；模型漏了不规则变化就补上。
func TestEnglishCard(t *testing.T) {
	r := newField(t).z.refs()
	for _, c := range []struct {
		in   string
		a    aiCard
		want string
	}{
		{"withdrew", aiCard{Base: "withdraw", Zh: "拿走"}, "withdraw｜withdrew, withdrawn｜取钱；撤回｜"},
		{"undertook", aiCard{Base: "undertake", Zh: "承担,着手做"}, "undertake｜undertook, undertaken｜承担、着手做｜"},
		{"took over", aiCard{Base: "take over", Zh: "接管。"}, "take over｜took over, taken over｜接管｜"},
		{"sheds", aiCard{Base: "shed", Zh: "棚子"}, "shed｜｜棚子｜"},
		{"kubelets", aiCard{Base: "kubelet", Zh: "节点代理"}, "kubelet｜｜节点代理｜词典里查不到"},
		{"bandwith", aiCard{Base: "bandwidth", Zh: "带宽"}, "bandwidth｜｜带宽｜还原成这个对吗"},
	} {
		if len(r.dict) < 1000 && strings.HasSuffix(c.want, "｜") && r.en[c.a.Base].Ja == "" {
			continue // 这台机器上没有系统词典
		}
		got, doubt := r.enCard(c.in, c.a)
		if s := got.Ja + "｜" + got.Side + "｜" + got.Zh + "｜" + doubt; s != c.want {
			t.Errorf("%s → %s，要 %s", c.in, s, c.want)
		}
	}
}

func TestJapaneseRelated(t *testing.T) {
	for _, c := range []struct {
		in   string
		a    aiCard
		want string // 卡片｜哪儿信不过
	}{
		{"減らしました", aiCard{Base: "減らす", Kana: "へらす", Verb: "五段", Zh: "减少"}, "減らします へらします｜"},
		{"高くなかった", aiCard{Base: "高い", Kana: "たかい", Verb: "无", Zh: "贵"}, "高い たかい｜"},
		{"静かに", aiCard{Base: "静か", Kana: "しずか", Verb: "无", Zh: "安静"}, "静か しずか｜"},
		{"来なかった", aiCard{Base: "来る", Kana: "くる", Verb: "カ変", Zh: "来"}, "来ます きます｜"},
		{"ご査収ください", aiCard{Base: "査収する", Kana: "さしゅうする", Verb: "サ変", Zh: "查收"}, "査収します さしゅうします｜"},
		{"分かりました", aiCard{Base: "分かる", Kana: "わかる", Verb: "五段", Zh: "懂"}, "分かります わかります｜"},
		{"わかりました", aiCard{Base: "分かる", Kana: "わかる", Verb: "五段", Zh: "懂"}, "分かります わかります｜"},
		{"シテム", aiCard{Base: "システム", Kana: "しすてむ", Verb: "无", Zh: "系统"}, "システム システム｜还原成这个对吗"},
		{"行った", aiCard{Base: "いく", Kana: "いく", Verb: "五段", Zh: "去"}, "いきます いきます｜还原成这个对吗"},
		{"手紙", aiCard{Base: "手紙", Kana: "てがみ", Verb: "无", Zh: "信（てがみ）"}, "手紙 てがみ｜中文里混进了假名"},
		{"変更", aiCard{Base: "変更", Kana: "へんこう", Verb: "サ変", Zh: "变更"}, "変更 へんこう｜"},
		{"変更しました", aiCard{Base: "変更する", Kana: "へんこう", Verb: "サ変", Zh: "变更"}, "変更します へんこうします｜"},
		{"静かに", aiCard{Base: "静か", Kana: "しずか", Verb: "五段", Zh: "安静"}, "静か しずか｜"},
	} {
		got, doubt := jaCard(c.in, c.a)
		if s := got.Ja + " " + got.Side + "｜" + doubt; s != c.want {
			t.Errorf("%s → %s，要 %s", c.in, s, c.want)
		}
	}
	// 他记的是假名，卡片也写假名；汉字写法留着认「在背」
	if c := asSeen("わかりました", cand{Ja: "分かります", Side: "わかります"}); c.Ja != "わかります" || c.Alt != "分かります" {
		t.Errorf("记的是假名：%+v", c)
	}
}

// ---------- 贴一坨、点候选、扔掉、撤掉 ----------

func (f *field) pasteSome() {
	f.t.Helper()
	left := aiItem{Lang: "en", Sure: true, Cards: []aiCard{{Base: "leave", Forms: "left, left", Zh: "离开"}, {Base: "left", Zh: "左边"}}}
	saw := aiItem{Lang: "en", Sure: true, Cards: []aiCard{{Base: "see", Forms: "saw, seen", Zh: "看见"}, {Base: "saw", Zh: "锯子"}}}
	typo := en1("bandwidth", "", "带宽")
	typo.Sure = false
	f.model = map[string]aiItem{"left": left, "saw": saw, "kubelet": en1("kubelet", "", "节点代理"), "bandwith": typo,
		"打ち合わせ": ja1("打ち合わせ", "うちあわせ", "无", "碰头"), "took over": en1("take over", "took over, taken over", "接管"), "冗余": {Lang: "zh", Sure: true}}
	f.paste = []raw{{"left", ""}, {"saw", "锯子"}, {"kubelet", ""}, {"bandwith", ""}, {"打ち合わせ", ""}, {"took over", "接管"},
		{"The server is down again.", ""}, {"冗余", ""}, {"Left", ""}}
	f.yomi["打ち合わせ"] = []string{"うちあわせ"}
	var n map[string]int
	f.call(f.z.handlePaste, `{"text":"left\nsaw 锯子\nkubelet bandwith\n……"}`, 200, &n)
	if n["in"] != 3 || n["ask"] != 3 || n["skip"] != 1 {
		f.t.Fatalf("收 3、拿不准 3、没收 1，得到 %v：%s", n, f.states())
	}
}

func TestZanciPaste(t *testing.T) {
	f := newField(t)
	f.pasteSome() // 一拨里头照贴的先后
	l := f.list()
	if len(l.Got) != 3 || l.Got[2].Cards[0].Ja != "take over" || l.Got[2].Cards[0].Side != "took over, taken over" || l.Got[1].Cards[0].Side != "うちあわせ" || l.Got[0].Cards[0].Ja != "saw" {
		t.Fatalf("收进去的不对（saw 他注了锯子，不用再问）：%+v", l.Got)
	}
	why := ""
	for _, a := range l.Asks {
		why += a.In + "：" + a.Why + "；"
	}
	if why != "left：是哪个；kubelet：词典里查不到；bandwith：还原成这个对吗；" {
		t.Fatalf("拿不准的不对：%s", why)
	}
	if len(l.Skips) != 1 || l.Skips[0].Why != "整句" {
		t.Fatalf("没收的只列整句，中文不提：%+v", l.Skips)
	}
	if got := strings.Join(f.asked, " "); got != "left saw（他注的：锯子） kubelet bandwith 打ち合わせ took over（他注的：接管） 冗余" {
		t.Fatalf("送去整理的：整句不送、重的不送、注的中文带上：%s", got)
	}
	f.call(f.z.handlePaste, `{"text":"  "}`, 400, nil)
	f.call(f.z.handlePaste, `{"text":"`+strings.Repeat("字", maxPaste+1)+`"}`, 400, nil)
	f.down = errors.New("连不上谷歌")
	if s := f.call(f.z.handlePaste, `{"text":"word"}`, 502, nil); !strings.Contains(s, "没收进去：连不上谷歌") {
		t.Fatalf("没成要说清楚：%s", s)
	}
}

// 贴得多，分几拨一起送：一个不少、先后不乱；模型漏掉的算没收。
func TestZanciPasteMany(t *testing.T) {
	f := newField(t)
	for i := 0; i < 2*sortChunk+7; i++ {
		w := "カ" + string([]rune("アイウエオカキクケコ")[i/10]) + string([]rune("サシスセソタチツテト")[i%10])
		f.paste = append(f.paste, raw{Text: w})
		if i != 50 {
			f.model[w] = ja1(w, w, "无", "意思")
		}
	}
	var n map[string]int
	f.call(f.z.handlePaste, `{"text":"一大坨"}`, 200, &n)
	if n["in"] != 2*sortChunk+6 || n["ask"] != 0 || n["skip"] != 1 {
		t.Fatalf("%v", n)
	}
	i := 0
	for _, it := range f.z.d.Items {
		if it.In != f.paste[i].Text {
			t.Fatalf("第 %d 个该是 %s，得到 %s", i, f.paste[i].Text, it.In)
		}
		i++
	}
}

func TestZanciPickDropUndo(t *testing.T) {
	f := newField(t)
	before, notes := f.jaInsert(), f.read(f.z.notebook())
	f.pasteSome()
	id := map[string]int{}
	for _, a := range f.list().Asks {
		id[a.In] = a.ID
	}
	f.call(f.z.handlePick, fmt.Sprintf(`{"id":%d,"n":5}`, id["left"]), 400, nil)
	f.call(f.z.handlePick, fmt.Sprintf(`{"id":%d,"n":0}`, id["left"]), 200, nil)
	f.call(f.z.handlePick, fmt.Sprintf(`{"id":%d,"n":0}`, id["left"]), 409, nil) // 点过了
	f.call(f.z.handleDrop, fmt.Sprintf(`{"id":%d}`, id["kubelet"]), 200, nil)
	if got := f.enInsert(); !strings.Contains(got, `s003,1,leave,"left, left",离开,攒词`) || strings.Contains(got, "kubelet") {
		t.Fatalf("点了 leave、扔了 kubelet：\n%s", got)
	}
	l := f.list()
	if len(l.Asks) != 1 || len(l.Got) != 4 || l.Got[0].Cards[0].Ja != "leave" { // 刚点进去的在头一个
		t.Fatalf("还剩 bandwith 等他点：%+v", l)
	}
	got := map[string]int{}
	for _, g := range l.Got {
		got[g.Cards[0].Ja] = g.ID
	}
	// 撤掉日语那个：两份表都一个字节不差地回到原样
	f.call(f.z.handleUndo, fmt.Sprintf(`{"id":%d}`, got["打ち合わせ"]), 200, nil)
	if f.jaInsert() != before || f.read(f.z.notebook()) != notes {
		t.Fatalf("撤掉以后没回到原样：\n%s\n%s", f.jaInsert(), f.read(f.z.notebook()))
	}
	f.call(f.z.handleUndo, fmt.Sprintf(`{"id":%d}`, got["打ち合わせ"]), 409, nil)
	// 撤掉的号不再用：不然新词会接上旧词的进度
	f.paste = []raw{{"打ち合わせ", ""}}
	f.call(f.z.handlePaste, `{"text":"打ち合わせ"}`, 200, nil)
	if !strings.HasSuffix(f.jaInsert(), "\ns003,2,打ち合わせ,うちあわせ,碰头,攒词,生词\n") {
		t.Fatalf("s002 撤过了，该用 s003：%s", f.jaInsert())
	}
	// 已经开始背的不撤
	learn := startLearning("2026-12-23")
	f.s.state["s003"] = &learn
	l = f.list()
	if !l.Got[0].Started {
		t.Fatalf("在背了的要标出来：%+v", l.Got[0])
	}
	f.call(f.z.handleUndo, fmt.Sprintf(`{"id":%d}`, l.Got[0].ID), 409, nil)
	if !strings.Contains(f.jaInsert(), "s003") {
		t.Fatal("在背的给撤掉了")
	}
}

// 英语那份的页面：转给日语那份；它没在跑就说人话。
func TestZanciProxy(t *testing.T) {
	f := newField(t)
	f.z.look("mitigated")
	ja := http.NewServeMux()
	f.z.register(ja)
	back := httptest.NewServer(ja)
	mux := http.NewServeMux()
	if err := zanciProxy(mux, back.URL); err != nil {
		t.Fatal(err)
	}
	get := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("{}")))
		return rec
	}
	if rec := get("GET", "/api/zanci"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "mitigated") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := get("POST", "/api/zanci/look"); rec.Code != 404 {
		t.Fatalf("按键那个口子不转：%d", rec.Code)
	}
	back.Close()
	if rec := get("GET", "/api/zanci"); rec.Code != 502 || !strings.Contains(rec.Body.String(), "日语那份") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
