package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParsePhoneWord(t *testing.T) {
	for in, want := range map[string]phoneWord{
		"見込み（みこみ） 预料，估计；可能性":       {Ja: "見込み", Kana: "みこみ", Zh: "预料，估计；可能性", Say: "みこみ"},
		"もちろん 当然，不用说":              {Ja: "もちろん", Zh: "当然，不用说", Say: "もちろん"},
		"入り組みます（いりくみます）错综复杂":       {Ja: "入り組みます", Kana: "いりくみます", Zh: "错综复杂", Say: "いりくみます"},
		"方(かた／ほう) 位；方面":            {Ja: "方", Kana: "かた／ほう", Zh: "位；方面", Say: "かた、ほう"},
		"見込み　预料":                   {Ja: "見込み", Zh: "预料", Say: "見込み"},
		"出張":                       {Ja: "出張", Say: "出張"},
		"見込み（重要） 预料":               {Ja: "見込み（重要）", Zh: "预料", Say: "見込み（重要）"},
		"コーヒー（コーヒー） 咖啡 （外来语）\n第二行": {Ja: "コーヒー", Kana: "コーヒー", Zh: "咖啡 （外来语） 第二行", Say: "コーヒー"},
	} {
		if got := parsePhoneWord(in); got != want {
			t.Errorf("%q：\n得到 %+v\n应是 %+v", in, got, want)
		}
	}
}

func phoneServer(t *testing.T, url string) (*phone, *fakeTasks, *http.ServeMux) {
	t.Helper()
	h, f := hardServer(t)
	f.items = []fakeTask{
		{ID: "a", Title: "見込み（みこみ） 预料", Status: "needsAction"},
		{ID: "b", Title: "牛乳（ぎゅうにゅう） 牛奶", Status: "completed"},
		{ID: "c", Title: "もちろん 当然", Status: "needsAction"},
	}
	p := &phone{h: h, url: url}
	h.changed = p.changed
	mux := http.NewServeMux()
	mux.HandleFunc("/", http.NotFound)
	p.register(mux)
	return p, f, mux
}

func ask(t *testing.T, mux http.Handler, method, path, body string) (int, []string) {
	t.Helper()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	var r struct {
		Words []phoneWord `json:"words"`
	}
	json.Unmarshal(w.Body.Bytes(), &r)
	var ja []string
	for _, x := range r.Words {
		ja = append(ja, x.ID+x.Ja)
	}
	return w.Code, ja
}

func TestPhoneListAndDone(t *testing.T) {
	_, f, mux := phoneServer(t, "")
	code, ja := ask(t, mux, "GET", "/api/phone/words", "")
	if code != 200 {
		t.Fatal(code)
	}
	same(t, ja, "a見込み", "cもちろん")
	if code, _ := ask(t, mux, "POST", "/api/phone/done", `{"id":"a"}`); code != 200 {
		t.Fatal(code)
	}
	same(t, f.open(), "もちろん 当然")
	_, ja = ask(t, mux, "GET", "/api/phone/words", "")
	same(t, ja, "cもちろん")
	// 20 秒里连着问，只去问一次 Google
	if n := strings.Count(strings.Join(f.calls, "\n"), "ls "); n != 1 {
		t.Errorf("问了 Google %d 次", n)
	}
	// 早就勾过的、没有的也算成，不然手机会一直重试
	for _, id := range []string{"a", "b", "没有"} {
		if code, _ := ask(t, mux, "POST", "/api/phone/done", `{"id":"`+id+`"}`); code != 200 {
			t.Errorf("%s：%d", id, code)
		}
	}
	if n := strings.Count(strings.Join(f.calls, "\n"), "done "); n != 1 {
		t.Errorf("勾了 %d 次：%v", n, f.calls)
	}
	if code, _ := ask(t, mux, "POST", "/api/phone/done", `{}`); code != 400 {
		t.Errorf("没带 id：%d", code)
	}
}

// 没网：报错，手机留着原来的；勾不成也得说，手机好下回再送。
func TestPhoneOffline(t *testing.T) {
	_, f, mux := phoneServer(t, "")
	f.down = true
	if code, _ := ask(t, mux, "GET", "/api/phone/words", ""); code != http.StatusBadGateway {
		t.Error(code)
	}
	if code, _ := ask(t, mux, "POST", "/api/phone/done", `{"id":"a"}`); code != http.StatusBadGateway {
		t.Error(code)
	}
	f.down = false
	ask(t, mux, "GET", "/api/phone/words", "")
	f.down = true
	if code, _ := ask(t, mux, "POST", "/api/phone/done", `{"id":"a"}`); code != http.StatusBadGateway {
		t.Error(code)
	}
	f.down = false
	_, ja := ask(t, mux, "GET", "/api/phone/words", "")
	same(t, ja, "a見込み", "cもちろん")
}

// 放了新的顽固词：叫一声手机，手机再来问时拿到的是新的，不是 20 秒内存着的旧的。
func TestPhoneCalledOnNewWord(t *testing.T) {
	called := make(chan string, 4)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called <- r.Method + " " + r.URL.Path }))
	defer ts.Close()
	p, _, mux := phoneServer(t, ts.URL)
	ask(t, mux, "GET", "/api/phone/words", "")
	p.h.s.state["3"] = lapsed(4, "2026-12-23")
	if _, err := p.h.syncOrRetry(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-called:
		if got != "POST /words" {
			t.Errorf("叫手机：%s", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("没叫手机")
	}
	_, ja := ask(t, mux, "GET", "/api/phone/words", "")
	if len(ja) != 3 || !strings.HasSuffix(ja[0], "集めます") {
		t.Errorf("应有新放的：%q", ja)
	}
}
