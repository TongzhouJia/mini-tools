package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// 手机主屏上的单词小组件（安卓 App「语音剪贴板」里的「单词」）：点一下念，点前面的圈就是学会了、划掉。
// 列表就是 Google Tasks 那个「日语」：顽固词照旧往里放，他自己往里写的也算。手机上没接 Google 的接口，
// 由这边代取、代勾；念的 mp3 也从这边拿，手机存着，电脑关着照样看、照样念。

const phoneHelp = `手机主屏的单词小组件（安卓 App「语音剪贴板」里的「单词」，只有日语那份有）：
  摆的就是 Tasks 的「日语」列表（顽固词自动进的那个，他自己写进去的也算），顺序一样。
  点词就念（跟卡片同一个声音），点前面的圈＝学会了，Tasks 里那条跟着勾掉；勾错了去 Tasks 的「已完成」里点回来。
  手机解锁时来拿一次；这边往列表里放了新词、勾了旧词，也会叫手机（-phone）来拿。
  GET /api/phone/words 给列表，POST /api/phone/done {"id":…} 勾掉一条。
`

const phoneFresh = 20 * time.Second // 这么久以内问第二遍，不再去问 Google（问一次要两三秒）

type phoneWord struct {
	ID   string `json:"id"` // 任务的 id，划掉时带回来
	Ja   string `json:"ja"`
	Kana string `json:"kana,omitempty"`
	Zh   string `json:"zh,omitempty"`
	Say  string `json:"say"` // 念哪几个字：拿去问 /api/audio
}

type phone struct {
	h   *hard
	url string // 手机上「语音剪贴板」常驻听着的地址；空＝不叫它

	mu    sync.Mutex
	words []phoneWord
	at    time.Time // words 是什么时候问来的
}

// 顽固词写成「見込み（みこみ） 预料，估计」；他自己写的多半是「词 中文」，也有只写一个词的。
var phoneKana = regexp.MustCompile(`^(.+?) ?[（(]([\p{Hiragana}\p{Katakana}ー・、，,／/～〜 ]+)[）)] ?(.*)$`)

func parsePhoneWord(text string) phoneWord {
	text = strings.Join(strings.Fields(text), " ")
	if m := phoneKana.FindStringSubmatch(text); m != nil {
		return phoneWord{Ja: m[1], Kana: m[2], Zh: m[3], Say: speechText(m[1], m[2])}
	}
	ja, zh, _ := strings.Cut(text, " ")
	return phoneWord{Ja: ja, Zh: zh, Say: speechText(ja, "")}
}

// list：列表里还没勾的，按 Tasks 里的顺序。调用前拿着 p.mu。
func (p *phone) list(ctx context.Context) ([]phoneWord, error) {
	if !p.at.IsZero() && time.Since(p.at) < phoneFresh {
		return p.words, nil
	}
	b, err := p.h.run(ctx, "ls", p.h.list, "--json")
	if err != nil {
		return nil, err
	}
	var items []struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Notes    string `json:"notes"`
		Status   string `json:"status"`
		Position string `json:"position"`
	}
	if err := json.Unmarshal(b, &items); err != nil {
		return nil, fmt.Errorf("gtasks 回的看不懂：%v", err)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Position < items[j].Position })
	out := []phoneWord{}
	for _, it := range items {
		text := it.Title
		if strings.TrimSpace(text) == "" { // 太长的整段在详情里，标题是空的
			text = it.Notes
		}
		if it.Status != "needsAction" || strings.TrimSpace(text) == "" {
			continue
		}
		w := parsePhoneWord(text)
		w.ID = it.ID
		out = append(out, w)
	}
	p.words, p.at = out, time.Now()
	return out, nil
}

// done：勾掉一条。已经不在列表里的（他在 Tasks 里勾过、删了）算成，免得手机一直重试。
func (p *phone) done(ctx context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	words, err := p.list(ctx)
	if err != nil {
		return err
	}
	for i, w := range words {
		if w.ID != id {
			continue
		}
		if _, err := p.h.run(ctx, "done", "--list", p.h.list, "--id", id); err != nil {
			return err
		}
		p.words = append(append([]phoneWord{}, words[:i]...), words[i+1:]...)
		log.Printf("小组件：划掉 %s", w.Ja)
		break
	}
	return nil
}

// changed：这边动了列表：下回重新问 Google，再叫手机来拿。手机不在家、关着就算了，它解锁时自己会来。
func (p *phone) changed() {
	p.mu.Lock()
	p.at = time.Time{}
	p.mu.Unlock()
	if p.url == "" {
		return
	}
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}} // 局域网地址，别走梯子
	r, err := c.Post(strings.TrimSuffix(p.url, "/")+"/words", "text/plain", nil)
	if err != nil {
		log.Printf("小组件：叫不到手机（%v），等它解锁自己来拿", err)
		return
	}
	r.Body.Close()
}

func (p *phone) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/phone/words", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		words, err := p.list(r.Context())
		p.mu.Unlock()
		if err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, map[string]any{"list": p.h.list, "words": words})
	})
	mux.HandleFunc("POST /api/phone/done", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ID string `json:"id"`
		}
		if err := readBody(r, &q); err != nil || q.ID == "" {
			fail(w, http.StatusBadRequest, "没说划掉哪条")
			return
		}
		if err := p.done(r.Context(), q.ID); err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
}
