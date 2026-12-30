package main

import (
	"encoding/csv"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// 今天的再过一遍：明天要考的那些，今天先原样过一遍。出哪些词、判会不会、没想起来的隔几张再来，都跟复习一样；
// 只有进度一个字不动：今天点会还是不会，明天照样全出现。

const againHelp = `今天的再过一遍（只有日语那份有）：
  今天的复习做完以后，首页左边那块多一个按钮：明天要考的那些，今天先原样过一遍。
  跟复习一模一样：看中文想日语，翻开以后空格＝没想起来、回车＝想起来了，没想起来的隔几张再来（最多两次）。
  只有一样不同：在哪一格、哪天考一个字不动，今天点会还是不会，明天照样全出现。
  中途退出去，再点就接着过剩下的；全过完了再点，从头再来一遍。Z 撤销上一下。
  每点一下往 记录/日期.csv 记一行，「哪一步」写「再过一遍」，隔几张又看的写「再过一遍再看」；过到哪了就是从这儿数的，不另外存。
`

const againStep, againMore, againBack = "再过一遍", "再过一遍再看", "再过一遍撤销"

type againCount struct {
	N    int `json:"n"`    // 一共几个
	Left int `json:"left"` // 这一遍还剩几个
}

// againWords：明天要考的词，和这一遍还没过到的。要拿着 s.mu。
func (s *server) againWords(words []word) (all, left []wordOut) {
	t := today()
	tm := addDays(t, 1)
	passes := s.againPasses(t)
	least := 0
	for _, w := range words {
		st := s.state[w.ID]
		if st == nil || st.Status != stLearning || st.Due > tm {
			continue
		}
		if n := passes[w.ID]; len(all) == 0 || n < least {
			least = n
		}
		all = append(all, wordOut{word: w, Level: st.Level, Lapses: st.Lapses})
	}
	for _, w := range all { // 过得最少的那些就是还剩的；刚学的新词一回没过，自然排进来
		if passes[w.ID] == least {
			left = append(left, w)
		}
	}
	return all, left
}

// againPasses：今天每个词再过了几回，从记录里数。没写结果的是最早那版只翻不判的，不算。
func (s *server) againPasses(day string) map[string]int {
	n := map[string]int{}
	b, err := os.ReadFile(filepath.Join(s.data, "记录", day+".csv"))
	if err != nil {
		return n
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\ufeff")))
	r.FieldsPerRecord = -1
	recs, _ := r.ReadAll() // 读坏了就当没过过，顶多从头再来
	for _, rec := range recs {
		if len(rec) < 7 {
			continue
		}
		switch id := rec[1]; {
		case rec[5] == againStep && rec[6] != "":
			n[id]++
		case rec[5] == againBack && n[id] > 0:
			n[id]--
		}
	}
	return n
}

// GET /api/again：这一遍还剩哪些。POST {id, ok, step} 或 {id, undo}：点了一下，只记一行，哪天考不动。
func (s *server) handleAgain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		words, _ := s.words()
		s.mu.Lock()
		defer s.mu.Unlock()
		all, left := s.againWords(words)
		if left == nil {
			left = []wordOut{}
		}
		writeJSON(w, map[string]any{"total": len(all), "words": left})
		return
	}
	var in struct {
		ID   string `json:"id"`
		OK   *bool  `json:"ok"`
		Step string `json:"step"` // review＝头一眼；relearn＝没想起来，隔几张又看的那一下
		Undo bool   `json:"undo"` // 撤的是头一眼那下
	}
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	step, result := againStep, "没想起来"
	switch {
	case in.Undo:
		step, result = againBack, ""
	case in.OK == nil: // 还开着只翻不判的那版页面
		fail(w, http.StatusBadRequest, "这页是旧的，刷新一下")
		return
	case *in.OK:
		result = "想起来了"
	}
	if !in.Undo && in.Step == "relearn" {
		step = againMore
	}
	wd, ok := s.find(in.ID)
	if !ok {
		fail(w, http.StatusNotFound, "词表里没有序号 "+in.ID)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state[in.ID]
	s.logLine(wd, step, result, st, st)
	writeJSON(w, map[string]any{})
}
