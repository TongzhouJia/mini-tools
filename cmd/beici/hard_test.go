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
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeTask struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

// fakeTasks：假的 gtasks，任务放内存里，最新加的在最上面。
type fakeTasks struct {
	mu       sync.Mutex
	items    []fakeTask
	n        int
	failAdds int // 再加几条以后就开始失败；0＝不失败
	down     bool
	calls    []string
}

func (f *fakeTasks) run(_ context.Context, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(args, " "))
	if f.down {
		return nil, errors.New("网络失败")
	}
	switch args[0] {
	case "ls":
		return json.Marshal(f.items)
	case "add":
		if f.failAdds > 0 {
			f.failAdds--
			if f.failAdds == 0 {
				f.down = true
			}
		}
		f.n++
		t := fakeTask{ID: fmt.Sprintf("t%d", f.n), Title: args[len(args)-1], Status: "needsAction"}
		f.items = append([]fakeTask{t}, f.items...)
		return json.Marshal(t)
	case "done":
		for i := range f.items {
			if f.items[i].ID == args[len(args)-1] {
				f.items[i].Status = "completed"
				return nil, nil
			}
		}
	}
	return nil, fmt.Errorf("没有这条：%v", args)
}

func (f *fakeTasks) open() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, t := range f.items {
		if t.Status == "needsAction" {
			out = append(out, t.Title)
		}
	}
	return out
}

func (f *fakeTasks) tick(title string) {
	for i := range f.items {
		if strings.HasPrefix(f.items[i].Title, title) {
			f.items[i].Status = "completed"
		}
	}
}

func hardServer(t *testing.T) (*hard, *fakeTasks) {
	t.Helper()
	dir, data := t.TempDir(), t.TempDir()
	csvText := "\ufeff序号,份,日文,假名,中文,来源,类别\n" +
		"1,1,見込み,みこみ,预料，估计；可能性,普通掌握,和语\n" +
		"2,1,もちろん,もちろん,当然，不用说,必会,和语\n" +
		"3,1,集めます,あつめます,收集,必会,和语\n" +
		"4,1,犠牲,ぎせい,牺牲,普通汉字,汉字词\n" +
		"5,1,牛乳,ぎゅうにゅう,牛乳,必会汉字,汉字词\n"
	if err := os.WriteFile(filepath.Join(dir, "001.csv"), []byte(csvText), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &server{dir: dir, data: data, state: map[string]*wordState{}, days: map[string]*dayStat{}}
	f := &fakeTasks{items: []fakeTask{{ID: "mine", Title: "见込み 我自己写的", Status: "needsAction"}}}
	h := newHard(s, "日语")
	h.run = f.run
	s.hard = h
	return h, f
}

func lapsed(n int, day string) *wordState {
	return &wordState{Status: stLearning, Level: 0, Lapses: n, Reviews: n, Last: day, Due: addDays(day, 1)}
}

func mustSync(t *testing.T, h *hard, added, open int) {
	t.Helper()
	r, err := h.sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r != (hardResult{added, open}) {
		t.Fatalf("应新放 %d、没勾的 %d，得到 %+v", added, open, r)
	}
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "｜") != strings.Join(want, "｜") {
		t.Fatalf("列表里应是 %q，得到 %q", want, got)
	}
}

func TestHardWords(t *testing.T) {
	var words []word
	state := map[string]*wordState{}
	put := func(id string, st *wordState) {
		words = append(words, word{ID: id, Ja: id})
		state[id] = st
	}
	put("栽三回", lapsed(3, "2026-12-23"))
	put("栽四回", lapsed(4, "2026-12-23"))
	put("栽六回", lapsed(6, "2026-12-23"))
	back := lapsed(5, "2026-12-22")
	*back = applyReview(*back, true, "2026-12-23")
	put("栽五回但今天想起来了", back)
	put("完全会", &wordState{Status: stKnown, Lapses: 9})
	words = append(words, word{ID: "没学过"})
	got := hardWords(words, state)
	if len(got) != 2 || got[0].ID != "栽六回" || got[1].ID != "栽四回" {
		t.Fatalf("应只有栽满四回又没想起来的、栽得多的在前，得到 %+v", got)
	}
}

func TestHardSyncDayByDay(t *testing.T) {
	h, f := hardServer(t)
	st := h.s.state
	mine := "见込み 我自己写的"
	mustSync(t, h, 0, 0)
	if len(f.calls) != 0 {
		t.Fatalf("一个顽固的都没有就别去连 Google：%v", f.calls)
	}

	// 第一天：两个够格，栽得多的在顶上
	st["1"], st["2"], st["3"] = lapsed(4, "2026-12-23"), lapsed(5, "2026-12-23"), lapsed(3, "2026-12-23")
	mustSync(t, h, 2, 2)
	miko, mochi, atsu := "見込み（みこみ） 预料，估计；可能性", "もちろん 当然，不用说", "集めます（あつめます） 收集"
	same(t, f.open(), mochi, miko, mine)
	mustSync(t, h, 0, 2) // 再跑一遍不重复放

	// 他看完勾掉一个：当天不再塞回来
	f.tick("見込み")
	mustSync(t, h, 0, 1)
	same(t, f.open(), mochi, mine)

	// 第二天：勾掉的那个又栽了，再放一条；没勾的留着、不塞一样的；集めます 栽到第四回，进来
	st["1"], st["2"], st["3"] = lapsed(5, "2026-12-24"), lapsed(6, "2026-12-24"), lapsed(4, "2026-12-24")
	mustSync(t, h, 2, 3)
	same(t, f.open(), miko, atsu, mochi, mine)

	// 第三天：もちろん 想起来了，那条照样摆着，不替他勾
	ns := applyReview(*st["2"], true, "2026-12-25")
	st["2"] = &ns
	mustSync(t, h, 0, 3)
	same(t, f.open(), miko, atsu, mochi, mine)

	// 隔两天又忘了：原来那条还在，不塞第二条
	ns = applyReview(ns, false, "2026-12-27")
	st["2"] = &ns
	mustSync(t, h, 0, 3)

	// 这会儿他勾掉了：刚栽的那回算在勾掉的那条头上，不能前脚勾后脚又放回来；等下回再栽
	f.tick("もちろん")
	mustSync(t, h, 0, 2)
	same(t, f.open(), miko, atsu, mine)
	ns = applyReview(ns, false, "2026-12-28")
	st["2"] = &ns
	mustSync(t, h, 1, 3)
	same(t, f.open(), mochi, miko, atsu, mine)

	for _, c := range f.calls {
		if strings.HasPrefix(c, "done") || strings.Contains(c, "mine") {
			t.Fatalf("只许往里添，勾了或者动了他自己写的：%s", c)
		}
	}
}

// 一下子冒出来一大摞：一天只放 hardDaily 个，最赖的先放；前头放的一个不动，剩下的隔天接着放。
func TestHardSyncDailyLimit(t *testing.T) {
	day := *fakeDay
	t.Cleanup(func() { *fakeDay = day })
	h, f := hardServer(t)
	var csvText strings.Builder
	csvText.WriteString("\ufeff序号,份,日文,假名,中文,来源,类别\n")
	for i := range hardDaily + 3 {
		id := fmt.Sprintf("n%02d", i)
		fmt.Fprintf(&csvText, "%s,2,词%02d,よみ,意思,必会,和语\n", id, i)
		h.s.state[id] = lapsed(4+i, "2026-12-23")
	}
	if err := os.WriteFile(filepath.Join(h.s.dir, "002.csv"), []byte(csvText.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	*fakeDay = "2026-12-23"
	mustSync(t, h, hardDaily, hardDaily)
	if top := f.open()[0]; !strings.HasPrefix(top, "词12") {
		t.Fatalf("栽得最多的该在顶上，得到 %s", top)
	}
	mustSync(t, h, 0, hardDaily) // 当天再跑几遍也不多放
	*fakeDay = "2026-12-24"
	mustSync(t, h, 3, hardDaily+3)
}

// 放到一半断网：已经放进去的不会再放一遍，网好了只补剩下的。
func TestHardSyncResumes(t *testing.T) {
	h, f := hardServer(t)
	for i, id := range []string{"1", "2", "3", "4"} {
		h.s.state[id] = lapsed(4+i, "2026-12-23")
	}
	f.failAdds = 2
	if _, err := h.sync(context.Background()); err == nil {
		t.Fatal("断网了应报错")
	}
	if n := len(f.open()); n != 3 { // 他自己那条＋放进去的两条
		t.Fatalf("断网前应放进去两条，列表里有 %d 条", n)
	}
	f.down = false
	mustSync(t, h, 2, 4)
	seen := map[string]bool{}
	for _, title := range f.open() {
		if seen[title] {
			t.Fatalf("放重了：%s", title)
		}
		seen[title] = true
	}
}

// 记账文件坏了：报错，不能当成空的又全放一遍。
func TestHardBadFile(t *testing.T) {
	h, f := hardServer(t)
	h.s.state["1"] = lapsed(4, "2026-12-23")
	os.WriteFile(h.path(), []byte("{坏了"), 0o644)
	if _, err := h.sync(context.Background()); err == nil || len(f.calls) != 0 {
		t.Fatalf("记账文件坏了应报错、什么都不放：%v %v", err, f.calls)
	}
}

func TestHardEndpoints(t *testing.T) {
	h, f := hardServer(t)
	h.s.state["1"] = lapsed(4, "2026-12-23")
	get := httptest.NewRecorder()
	h.handle(get, httptest.NewRequest(http.MethodGet, "/api/hard", nil))
	var g struct {
		List   string `json:"list"`
		Lapses int    `json:"lapses"`
		Words  []word `json:"words"`
	}
	if err := json.Unmarshal(get.Body.Bytes(), &g); err != nil || g.List != "日语" || g.Lapses != 4 || len(g.Words) != 1 || g.Words[0].Ja != "見込み" {
		t.Fatalf("GET 不对：%s", get.Body)
	}
	if len(f.calls) != 0 {
		t.Fatalf("GET 不该去连 Google：%v", f.calls)
	}
	post := httptest.NewRecorder()
	h.handle(post, httptest.NewRequest(http.MethodPost, "/api/hard", strings.NewReader("{}")))
	if post.Code != 200 || !strings.Contains(post.Body.String(), `"added":1`) {
		t.Fatalf("POST 不对：%d %s", post.Code, post.Body)
	}
	f.down = true
	bad := httptest.NewRecorder()
	h.handle(bad, httptest.NewRequest(http.MethodPost, "/api/hard", strings.NewReader("{}")))
	if bad.Code != http.StatusBadGateway || !strings.Contains(bad.Body.String(), "网络失败") {
		t.Fatalf("没网应报出来：%d %s", bad.Code, bad.Body)
	}
	h.tm.Lock()
	h.timer.Stop()
	h.tm.Unlock()
}

// 没背完就走了：最后按一下，过一会儿自己放；没网就再来。
func TestHardAfterAnswer(t *testing.T) {
	h, f := hardServer(t)
	h.idle = 20 * time.Millisecond
	f.down = true
	h.s.state["1"] = &wordState{Status: stLearning, Lapses: 3, Reviews: 3, Due: "2000-01-01"}
	w := httptest.NewRecorder()
	h.s.handleAnswer(w, httptest.NewRequest(http.MethodPost, "/api/answer", strings.NewReader(`{"id":"1","ok":false,"step":"review"}`)))
	if w.Code != 200 {
		t.Fatalf("记不上：%s", w.Body)
	}
	time.Sleep(50 * time.Millisecond)
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	for range 100 {
		if len(f.open()) == 2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("没自己放进去：%q", f.open())
}

// 英语那份不放。
func TestHardOffForEnglish(t *testing.T) {
	old := map[string]string{"lang": *lang, "port": fmt.Sprint(*port), "dir": *wordDir, "data": *dataDir, "voice": *voice, "tasks-list": *tasksTo}
	t.Cleanup(func() {
		*lang, *wordDir, *dataDir, *voice, *tasksTo = old["lang"], old["dir"], old["data"], old["voice"], old["tasks-list"]
		fmt.Sscan(old["port"], port)
	})
	if *tasksTo != "日语" {
		t.Fatalf("日语那份默认应放进「日语」，得到 %q", *tasksTo)
	}
	*lang = "en"
	if err := applyLang(); err != nil {
		t.Fatal(err)
	}
	if *tasksTo != "" {
		t.Fatalf("英语那份不该放，得到 %q", *tasksTo)
	}
}
