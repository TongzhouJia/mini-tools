package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// 顽固词：复习时一共栽满四回、最近这回还是没想起来的，单独拎出来放进 Google Tasks 的一个列表，
// 手机主屏的小组件随时看得见。看归 Tasks，考还归第二天的复习。

const (
	hardLapses = 4  // 复习时一共栽满几回算顽固。栽三回的，下一回有一半自己就翻过来了，放进去只会堆满
	hardMax    = 10 // 列表里最多同时放几个：堆多了就没心思看了
	hardIdle   = 10 * time.Minute
	hardTries  = 6
)

const hardHelp = `顽固词（只有日语那份有）：
  复习时一共栽满 4 回、最近这回还是没想起来的，算顽固。跟是什么词没关系，只看栽了几回。
  复习完，结算页把它们单独列出来，同时放进 Google Tasks 的「日语」列表（-tasks-list 换列表，写空就关掉）：
  一个词一条，日文、假名、中文都在标题上，扫一眼就看全。最多同时放 10 个，多了先放栽得最多的。
  · 哪天复习想起来了，自动替他勾掉。
  · 还没勾的就留着，不会再塞一条一样的（他写在详情里的东西也还在）。
  · 他自己勾掉了、之后复习又栽了，再放一条新的。
  · 列表里他自己写的一概不碰：只认自己放进去的那几条（id 记在 -data 的 顽固词.json）。
  没背完就走了的，最后按一下过 10 分钟自己放；没放成（没网）隔 10 分钟再试，最多 6 次，起服务时也对一遍。
  靠 gtasks 这个命令读写。
`

// hardWords：现在算顽固的，栽得多的在前，最多 hardMax 个。
// 最近这回没想起来的一定在第 0 格（明天）；想起来了就挪出第 0 格，自然不算了。
func hardWords(words []word, state map[string]*wordState) []word {
	out := []word{}
	for _, w := range words {
		if st := state[w.ID]; st != nil && st.Status == stLearning && st.Level == 0 && st.Lapses >= hardLapses {
			out = append(out, w)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return state[out[i].ID].Lapses > state[out[j].ID].Lapses })
	return out[:min(len(out), hardMax)]
}

// hardTitle：一眼看全的一行，不用点开。
func hardTitle(w word) string {
	t := w.Ja
	if w.Kana != "" {
		t += "（" + w.Kana + "）"
	}
	return strings.Join(strings.Fields(t+" "+w.Zh), " ")
}

// hardNote：放进 Tasks 的一条。
type hardNote struct {
	Task string `json:"task"` // 任务的 id
	Day  string `json:"day"`  // 哪天栽了放的：他看完勾掉了，得等之后又栽了才再放
	Word string `json:"word"` // 只给人看
}

type hardResult struct {
	Added  int `json:"added"`
	Closed int `json:"closed"` // 想起来了、替他勾掉的
	Open   int `json:"open"`   // 列表里现在还没勾的（只数自己放的）
}

type hard struct {
	s    *server
	list string
	run  func(ctx context.Context, args ...string) ([]byte, error) // 调 gtasks
	idle time.Duration

	changed func() // 列表动过了（放了新的、勾了旧的），告诉手机小组件；没有就是 nil

	mu sync.Mutex // 一回只对一遍

	tm    sync.Mutex
	timer *time.Timer
	tries int
}

func newHard(s *server, list string) *hard {
	return &hard{s: s, list: list, run: runGtasks, idle: hardIdle}
}

func runGtasks(ctx context.Context, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "gtasks", args...).Output()
	if err == nil {
		return out, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
			lines := strings.Split(msg, "\n")
			return nil, errors.New(lines[len(lines)-1])
		}
	}
	if ctx.Err() != nil {
		return nil, errors.New("等 Google 等太久了")
	}
	return nil, err
}

func (h *hard) path() string { return filepath.Join(h.s.data, "顽固词.json") }

func (h *hard) load() (map[string]hardNote, error) {
	notes := map[string]hardNote{}
	b, err := os.ReadFile(h.path())
	if errors.Is(err, os.ErrNotExist) {
		return notes, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &notes); err != nil {
		return nil, fmt.Errorf("%s 读不懂（%v）", h.path(), err)
	}
	return notes, nil
}

func (h *hard) save(notes map[string]hardNote) error {
	b, err := json.MarshalIndent(notes, "", " ")
	if err != nil {
		return err
	}
	tmp := h.path() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, h.path())
}

// now：现在的顽固词，和每个词最近一回栽在哪天。
func (h *hard) now() ([]word, map[string]string) {
	words, _ := h.s.words()
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	want := hardWords(words, h.s.state)
	last := map[string]string{}
	for _, w := range want {
		last[w.ID] = h.s.state[w.ID].Last
	}
	return want, last
}

// openTasks：列表里还没勾的任务 id（他自己写的也在里面，只用来查）。
func (h *hard) openTasks(ctx context.Context) (map[string]bool, error) {
	b, err := h.run(ctx, "ls", h.list, "--json")
	if err != nil {
		return nil, err
	}
	var items []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(b, &items); err != nil {
		return nil, fmt.Errorf("gtasks 回的看不懂：%v", err)
	}
	open := map[string]bool{}
	for _, it := range items {
		if it.Status == "needsAction" {
			open[it.ID] = true
		}
	}
	return open, nil
}

// sync：让列表跟现在的顽固词对上。多跑几遍也不会重复放；放到一半断了，下回接着放剩下的。
func (h *hard) sync(ctx context.Context) (hardResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var res hardResult
	want, last := h.now()
	notes, err := h.load()
	if err != nil {
		return res, err
	}
	if len(want) == 0 && len(notes) == 0 {
		return res, nil
	}
	open, err := h.openTasks(ctx)
	if err != nil {
		return res, err
	}
	wanted := map[string]bool{}
	var add []word
	for _, w := range want {
		wanted[w.ID] = true
		n, had := notes[w.ID]
		switch {
		case had && open[n.Task]:
			res.Open++
		case !had || last[w.ID] > n.Day:
			add = append(add, w)
		}
	}
	for id, n := range notes {
		if wanted[id] {
			continue
		}
		if open[n.Task] {
			if _, err := h.run(ctx, "done", "--list", h.list, "--id", n.Task); err != nil {
				return res, err
			}
			res.Closed++
		}
		delete(notes, id)
		if err := h.save(notes); err != nil {
			return res, err
		}
	}
	for i := len(add) - 1; i >= 0; i-- { // 后加的排在最上面，所以倒着加：栽得最多的在顶上
		w := add[i]
		b, err := h.run(ctx, "add", "--list", h.list, "--json", "--", hardTitle(w))
		if err != nil {
			return res, err
		}
		var t struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(b, &t); err != nil || t.ID == "" {
			return res, fmt.Errorf("gtasks 没说建好的是哪条：%s", strings.TrimSpace(string(b)))
		}
		notes[w.ID] = hardNote{Task: t.ID, Day: last[w.ID], Word: w.Ja}
		if err := h.save(notes); err != nil {
			return res, err
		}
		res.Added++
		res.Open++
	}
	return res, nil
}

// syncOrRetry：对一遍；没成就隔一会儿自己再来。
func (h *hard) syncOrRetry() (hardResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := h.sync(ctx)
	h.tm.Lock()
	defer h.tm.Unlock()
	if err == nil {
		h.tries = 0
		if h.timer != nil {
			h.timer.Stop()
		}
		if res.Added+res.Closed > 0 {
			log.Printf("顽固词：放进「%s」%d 个，勾掉 %d 个，现在没勾的 %d 个", h.list, res.Added, res.Closed, res.Open)
			if h.changed != nil {
				go h.changed()
			}
		}
		return res, nil
	}
	h.tries++
	log.Printf("顽固词没放成（第 %d 次）：%v", h.tries, err)
	if h.tries < hardTries {
		h.arm(h.idle)
	} else {
		h.tries = 0
	}
	return res, err
}

// later：过一会儿对一遍；再叫一次就重新数。复习记一下、撤一下都叫它：没背完就走了的，也能放进去。
func (h *hard) later(d time.Duration) {
	h.tm.Lock()
	defer h.tm.Unlock()
	h.arm(d)
}

func (h *hard) arm(d time.Duration) {
	if h.timer != nil {
		h.timer.Stop()
	}
	h.timer = time.AfterFunc(d, func() { h.syncOrRetry() })
}

// GET /api/hard：现在的顽固词，马上回。POST：放进 Tasks，放完才回。
func (h *hard) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		want, _ := h.now()
		writeJSON(w, map[string]any{"list": h.list, "lapses": hardLapses, "words": want})
		return
	}
	res, err := h.syncOrRetry()
	if err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, res)
}
