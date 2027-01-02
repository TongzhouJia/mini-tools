package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type pileRig struct {
	t *testing.T
	s *server
}

// 第 20 课五个词：政策 跟课走，割れます 放句子里，两个片假名分在两组，持ち込みます 是复合词；s001 是自己攒的动词。
func newPileRig(t *testing.T, piles string) pileRig {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "020.csv"), []byte("序号,份,日文,假名,中文,来源,类别\n"+
		"1,20,割れます,われます,碎,必会,和语\n2,20,政策,せいさく,政策,必会,汉字词\n3,20,テスト,テスト,考试,必会,片假名\n"+
		"4,20,チーム,チーム,团队,必会,片假名\n5,20,持ち込みます,もちこみます,带进去,必会,和语\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "021.csv"), []byte("序号,份,日文,假名,中文,来源,类别\n6,21,地震,じしん,地震,必会,汉字词\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "生词插队.csv"), []byte("序号,份,日文,假名,中文,来源,类别\ns001,20,叩きます,たたきます,敲,攒词,生词\n"), 0o644)
	if piles != "" {
		os.WriteFile(filepath.Join(dir, pilesName), []byte(piles), 0o644)
	}
	return pileRig{t, &server{dir: dir, data: t.TempDir(), days: map[string]*dayStat{}, state: map[string]*wordState{}}}
}

const somePiles = "\ufeff序号,堆,组,次,日文\n1,放句子里,,,割れます\n3,片假名,2,1,テスト\n4,片假名,1,1,チーム\n5,复合词,1,1,持ち込みます\n"

func (r pileRig) get(h http.HandlerFunc, path string, v any) int {
	r.t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", path, nil))
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			r.t.Fatalf("%s：%v %s", path, err, rec.Body)
		}
	}
	return rec.Code
}

func (r pileRig) post(h http.HandlerFunc, body string) {
	r.t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("POST", "/", strings.NewReader(body)))
	if rec.Code != 200 {
		r.t.Fatalf("%s → %d %s", body, rec.Code, rec.Body)
	}
}

type lessonOut struct {
	Part, Size  int
	Words, Pool []word
}

func idsOf(ws []word) string {
	var ids []string
	for _, w := range ws {
		ids = append(ids, w.ID)
	}
	return strings.Join(ids, " ")
}

func (r pileRig) lesson(pile string) (l lessonOut) {
	r.t.Helper()
	path := "/api/lesson"
	if pile != "" {
		path += "?pile=" + url.QueryEscape(pile)
	}
	if code := r.get(r.s.handleLesson, path, &l); code != 200 {
		r.t.Fatalf("%s → %d", path, code)
	}
	return l
}

func TestPilesStayOutOfLessons(t *testing.T) {
	defer func(l, d string) { *lang, *fakeDay = l, d }(*lang, *fakeDay)
	*lang, *fakeDay = "ja", "2027-01-02"
	r := newPileRig(t, somePiles)
	if l := r.lesson(""); l.Part != 20 || l.Size != 2 || idsOf(l.Words) != "s001 2" {
		t.Fatalf("第 20 课该只剩攒的那个和 政策：%+v", l)
	}
	var h struct {
		Fresh, InSents, TodayParts int
		Next                       nextLesson
		Piles                      []pileOut
	}
	r.get(r.s.handleHome, "/api/home", &h)
	if h.Fresh != 6 || h.InSents != 1 || h.Next.Left != 2 || h.Next.Size != 2 {
		t.Fatalf("还没学 6 个、放句子里 1 个、这课 2 个：%+v", h)
	}
	if len(h.Piles) != 2 || h.Piles[0] != (pileOut{Name: "片假名", Total: 2, Left: 2, Group: 1, N: 1}) || h.Piles[1].Name != "复合词" {
		t.Fatalf("首页两堆不对：%+v", h.Piles)
	}
	r.post(r.s.handleMark, `{"id":"s001","action":"learn"}`)
	r.post(r.s.handleMark, `{"id":"2","action":"known"}`)
	if l := r.lesson(""); l.Part != 21 || idsOf(l.Words) != "6" {
		t.Fatalf("第 20 课跟课走的过完了，该到 21 课：%+v", l)
	}
}

// 一堆一组一组来；过到一半、考到一半退出去，再进来接着；不算在一天几课里；不耽误那一课。
func TestPileGroups(t *testing.T) {
	defer func(l, d string) { *lang, *fakeDay = l, d }(*lang, *fakeDay)
	*lang, *fakeDay = "ja", "2027-01-02"
	r := newPileRig(t, somePiles)
	if l := r.lesson("片假名"); l.Part != 1 || idsOf(l.Words) != "4" || len(l.Pool) != 0 {
		t.Fatalf("第 1 组该是 チーム：%+v", l)
	}
	r.post(r.s.handleMark, `{"id":"4","action":"learn"}`)
	if l := r.lesson("片假名"); l.Part != 1 || len(l.Words) != 0 || idsOf(l.Pool) != "4" {
		t.Fatalf("第一遍过完、两轮没考就退了，该带回来接着考：%+v", l)
	}
	r.post(r.s.handleAnswer, `{"id":"4","ok":false,"step":"round1"}`)
	if l := r.lesson("片假名"); idsOf(l.Pool) != "4" {
		t.Fatalf("只考了一轮，还该带回来：%+v", l)
	}
	r.post(r.s.handleAnswer, `{"id":"4","ok":true,"step":"round2"}`)
	if l := r.lesson("片假名"); l.Part != 2 || idsOf(l.Words) != "3" || len(l.Pool) != 0 {
		t.Fatalf("考完两轮该到第 2 组：%+v", l)
	}
	var h struct{ TodayParts, TodayWords int }
	r.get(r.s.handleHome, "/api/home", &h)
	if h.TodayParts != 0 || h.TodayWords != 1 {
		t.Fatalf("单独背的不算一课：%+v", h)
	}
	if l := r.lesson(""); l.Part != 20 || l.Size != 2 || len(l.Pool) != 0 {
		t.Fatalf("那一课不该跟着变：%+v", l)
	}
	r.post(r.s.handleMark, `{"id":"3","action":"known"}`)
	if l := r.lesson("片假名"); l.Part != 0 || len(l.Words)+len(l.Pool) != 0 {
		t.Fatalf("两组都过完了：%+v", l)
	}
	if code := r.get(r.s.handleLesson, "/api/lesson?pile="+url.QueryEscape("放句子里"), &lessonOut{}); code != 404 {
		t.Fatalf("放句子里的不出卡，要 404，得到 %d", code)
	}
}

// 没有分堆那份、或者它坏了：跟从前一样全跟着课走。
func TestNoPiles(t *testing.T) {
	defer func(l, d string) { *lang, *fakeDay = l, d }(*lang, *fakeDay)
	*lang, *fakeDay = "ja", "2027-01-02"
	for name, text := range map[string]string{"没有": "", "坏了": "序号,堆,组,次\n3,片假名,一,1\n"} {
		r := newPileRig(t, text)
		if l := r.lesson(""); idsOf(l.Words) != "s001 1 2 3 4 5" {
			t.Fatalf("分堆那份%s，该六个都在：%+v", name, l)
		}
		var h struct{ Piles []pileOut }
		if r.get(r.s.handleHome, "/api/home", &h); len(h.Piles) != 0 {
			t.Fatalf("分堆那份%s，首页不该有堆：%+v", name, h.Piles)
		}
	}
}

// 攒词：一课里只剩分出去的，就不算接下来要学的课；分出去的词又被攒到，照样进卡片。
func TestCaughtWordsSkipPiles(t *testing.T) {
	r := newPileRig(t, somePiles)
	words, _ := r.s.words()
	st := map[string]*wordState{"s001": {Status: stLearning}, "2": {Status: stKnown}}
	if got := nextPart("ja", words, st, 0); got != 21 {
		t.Fatalf("20 课跟课走的都过了，该插到 21，得到 %d", got)
	}
	if why := inDeck("ja", words, map[string]*wordState{}, 20, cand{Ja: "割れます", Side: "われます"}); why != "" {
		t.Fatalf("割れます 放句子里了，攒到该进卡片，却说「%s」", why)
	}
	if why := inDeck("ja", words, map[string]*wordState{}, 20, cand{Ja: "政策", Side: "せいさく"}); why == "" {
		t.Fatal("政策 就在这一课，不该再进一张")
	}
}
