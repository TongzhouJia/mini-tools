package main

import (
	"encoding/csv"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// 今天的再过一遍：今天过过、明天要考的词，今天想再翻一遍。只翻，进度一个字不动。

const againHelp = `今天的再过一遍（只有日语那份有）：
  今天的复习做完以后，首页左边那块多一个按钮：今天过过、明天要考的（新学的、复习没想起来的）打乱了再翻一遍。
  看中文想日语，翻开念一遍，空格、回车都是下一个，不问想没想起来。在哪一格、哪天考一个字不动，明天照考。
  中途退出去，再点就接着过剩下的；全过完了再点，从头再来一遍。Z 退回上一个。
  每翻一张往 记录/日期.csv 记一行，「哪一步」写「再过一遍」；过到哪了就是从这儿数的，不另外存。
`

const againStep, againBack = "再过一遍", "再过一遍撤销"

type againCount struct {
	N    int `json:"n"`    // 一共几个
	Left int `json:"left"` // 这一遍还剩几个
}

// againWords：今天能再过的词，和这一遍还没过到的。要拿着 s.mu。
func (s *server) againWords(words []word) (all, left []word) {
	t := today()
	tm := addDays(t, 1)
	passes := s.againPasses(t)
	least := 0
	for _, w := range words {
		st := s.state[w.ID]
		if st == nil || st.Status != stLearning || st.Due != tm || (st.First != t && st.Last != t) {
			continue
		}
		if n := passes[w.ID]; len(all) == 0 || n < least {
			least = n
		}
		all = append(all, w)
	}
	for _, w := range all { // 过得最少的那些就是还剩的；刚学的新词一回没过，自然排进来
		if passes[w.ID] == least {
			left = append(left, w)
		}
	}
	return all, left
}

// againPasses：今天每个词再过了几回，从记录里数。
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
		if len(rec) < 6 {
			continue
		}
		switch rec[5] {
		case againStep:
			n[rec[1]]++
		case againBack:
			n[rec[1]]--
		}
	}
	return n
}

// GET /api/again：这一遍还剩哪些。POST {id, undo}：翻过一张，只记一行。
func (s *server) handleAgain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		words, _ := s.words()
		s.mu.Lock()
		defer s.mu.Unlock()
		all, left := s.againWords(words)
		if left == nil {
			left = []word{}
		}
		writeJSON(w, map[string]any{"total": len(all), "words": left})
		return
	}
	var in struct {
		ID   string `json:"id"`
		Undo bool   `json:"undo"`
	}
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	wd, ok := s.find(in.ID)
	if !ok {
		fail(w, http.StatusNotFound, "词表里没有序号 "+in.ID)
		return
	}
	step := againStep
	if in.Undo {
		step = againBack
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state[in.ID]
	s.logLine(wd, step, "", st, st)
	writeJSON(w, map[string]any{})
}
