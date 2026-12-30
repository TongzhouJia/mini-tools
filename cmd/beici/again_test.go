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
			Words []wordOut
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v：%s", err, w.Body)
		}
		ids := ""
		for _, x := range out.Words {
			ids += x.ID
			if x.Level != s.state[x.ID].Level {
				t.Fatalf("%s 在第 %d 格，页面上拿到的是第 %d 格", x.ID, s.state[x.ID].Level, x.Level)
			}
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

	want("明天要考的全在，今天没见过的也在", 3, "124")
	post(`{"id":"1","ok":false,"step":"review"}`, 200)
	want("没想起来的也算过了一回", 3, "24")
	post(`{"id":"1","ok":false,"step":"relearn"}`, 200)
	post(`{"id":"1","ok":true,"step":"relearn"}`, 200)
	want("隔几张又看的不多算", 3, "24")
	post(`{"id":"1","undo":true}`, 200)
	want("撤回来", 3, "124")
	post(`{"id":"1","undo":true}`, 200)
	want("多撤一下也不乱", 3, "124")
	post(`{"id":"1"}`, 400) // 还开着只翻不判的那版页面
	want("旧页面点的不算", 3, "124")
	post(`{"id":"1","ok":true,"step":"review"}`, 200)
	post(`{"id":"2","ok":false,"step":"review"}`, 200)
	want("过了两个，接着过剩下的", 3, "4")
	post(`{"id":"4","ok":true,"step":"review"}`, 200)
	want("全过完了，再来就是从头", 3, "124")
	post(`{"id":"99","ok":true,"step":"review"}`, 404)

	w := httptest.NewRecorder()
	s.handleHome(w, httptest.NewRequest(http.MethodGet, "/api/home", nil))
	var home struct {
		Tomorrow int
		Recent   dayStat
		Again    *againCount
	}
	json.Unmarshal(w.Body.Bytes(), &home)
	if home.Again == nil || *home.Again != (againCount{3, 3}) || home.Tomorrow != 3 || home.Recent != (dayStat{}) {
		t.Fatalf("首页：%s", w.Body)
	}

	// 进度一个字不许动：内存里、文件里都一样
	if now, _ := json.Marshal(s.state); string(now) != string(mem) {
		t.Fatalf("进度变了：\n%s\n%s", mem, now)
	}
	if now, _ := os.ReadFile(s.statePath()); string(now) != string(file) {
		t.Fatal("state.json 变了")
	}

	// 第二天的复习：今天点会的（1、4）、点不会的（2）一个不少，跟今天再过的是同一批
	*fakeDay = "2026-12-31"
	w = httptest.NewRecorder()
	s.handleReview(w, httptest.NewRequest(http.MethodGet, "/api/review", nil))
	var due []wordOut
	json.Unmarshal(w.Body.Bytes(), &due)
	ids := ""
	for _, x := range due {
		ids += x.ID
	}
	if ids != "124" {
		t.Fatalf("第二天该考的是 124，拿到 %s", ids)
	}

	*fakeDay = "2026-12-30"
	s.state["6"] = learning(0, "2026-12-31", "2026-12-30", "") // 又学了一个新的：只剩它没过
	want("后学的新词", 4, "6")
}
