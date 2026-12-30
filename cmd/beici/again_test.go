package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgain(t *testing.T) {
	day := *fakeDay
	*fakeDay = "2026-12-30"
	t.Cleanup(func() { *fakeDay = day })
	root := t.TempDir()
	dir, data := filepath.Join(root, "词"), filepath.Join(root, "beici")
	os.MkdirAll(dir, 0o755)
	os.MkdirAll(data, 0o755)
	os.WriteFile(filepath.Join(dir, "001.csv"), []byte("序号,份,日文,假名,中文\n"+
		"1,1,新学,しん,今天新学的\n2,1,忘れ,わすれ,今天复习没想起来的\n3,1,覚え,おぼえ,今天复习想起来的\n"+
		"4,1,明日,あした,明天要考、今天没见过的\n5,1,会う,あう,完全会的\n6,1,未だ,まだ,还没学的\n"), 0o644)
	learning := func(level int, due, first, last string) *wordState {
		return &wordState{Status: stLearning, Level: level, Due: due, First: first, Last: last}
	}
	s := &server{dir: dir, data: data, days: map[string]*dayStat{}, state: map[string]*wordState{
		"1": learning(0, "2026-12-31", "2026-12-30", ""),
		"2": learning(0, "2026-12-31", "2026-12-28", "2026-12-30"),
		"3": learning(1, "2027-01-01", "2026-12-28", "2026-12-30"),
		"4": learning(1, "2026-12-31", "2026-12-27", "2026-12-29"),
		"5": {Status: stKnown, First: "2026-12-30"},
	}}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	file, _ := os.ReadFile(s.statePath())
	mem, _ := json.Marshal(s.state)

	get := func() (int, string) {
		t.Helper()
		w := httptest.NewRecorder()
		s.handleAgain(w, httptest.NewRequest(http.MethodGet, "/api/again", nil))
		var out struct {
			Total int
			Words []word
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v：%s", err, w.Body)
		}
		ids := ""
		for _, x := range out.Words {
			ids += x.ID
		}
		return out.Total, ids
	}
	post := func(body string, code int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.handleAgain(w, httptest.NewRequest(http.MethodPost, "/api/again", strings.NewReader(body)))
		if w.Code != code {
			t.Fatalf("%s：%d %s", body, w.Code, w.Body)
		}
	}
	want := func(what string, total int, ids string) {
		t.Helper()
		if n, got := get(); n != total || got != ids {
			t.Fatalf("%s：一共 %d 剩 %q，该是 %d 剩 %q", what, n, got, total, ids)
		}
	}

	want("只有今天过过、明天要考的", 2, "12")
	post(`{"id":"1"}`, 200)
	want("过了一个，接着过剩下的", 2, "2")
	post(`{"id":"1","undo":true}`, 200)
	want("撤回来", 2, "12")
	post(`{"id":"1"}`, 200)
	post(`{"id":"2"}`, 200)
	want("全过完了，再来就是从头", 2, "12")
	post(`{"id":"99"}`, 404)

	w := httptest.NewRecorder()
	s.handleHome(w, httptest.NewRequest(http.MethodGet, "/api/home", nil))
	var home struct {
		Tomorrow int
		Recent   dayStat
		Again    *againCount
	}
	json.Unmarshal(w.Body.Bytes(), &home)
	if home.Again == nil || *home.Again != (againCount{2, 2}) || home.Tomorrow != 3 || home.Recent != (dayStat{}) {
		t.Fatalf("首页：%s", w.Body)
	}

	// 进度一个字不许动：内存里、文件里都一样
	if now, _ := json.Marshal(s.state); string(now) != string(mem) {
		t.Fatalf("进度变了：\n%s\n%s", mem, now)
	}
	if now, _ := os.ReadFile(s.statePath()); string(now) != string(file) {
		t.Fatal("state.json 变了")
	}

	s.state["6"] = learning(0, "2026-12-31", "2026-12-30", "") // 又学了一个新的：只剩它没过
	want("后学的新词", 3, "6")
	*fakeDay = "2026-12-31"
	want("到了第二天就没了，该走复习", 0, "")
}
