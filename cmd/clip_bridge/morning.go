package main

// 「明早」：手机上（语音剪贴板 App 或这个页面）记一笔，第二天早上第一次碰电脑键盘时，
// morning-mail（~/.local/libexec/morning-mail.py）把攒下的全发成一封邮件，发完删掉。
// 一条都没有就不发。2026-12-13 他要的：原来每天早上无脑发一封「开工」，改成有事才发。
//
// 跟中转站的条目分开存（morning.json）：不受 24 小时自动删管，发了才删。

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Note struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	Created int64  `json:"created"` // Unix 秒
	From    string `json:"from"`
}

var (
	noteMu sync.Mutex
	notes  []Note // 先记的在前
)

func notesPath() string { return filepath.Join(dataDir, "morning.json") }

func loadNotes() error {
	b, err := os.ReadFile(notesPath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, &notes)
}

// 调用前必须持有 noteMu。
func saveNotes() error {
	if notes == nil {
		notes = []Note{}
	}
	b, err := json.MarshalIndent(notes, "", "  ")
	if err != nil {
		return err
	}
	tmp := notesPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, notesPath())
}

// GET  /api/morning           → {"notes": [...]}，先记的在前
// POST /api/morning {"text"}  → 记一条
func handleMorning(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		noteMu.Lock()
		out := append([]Note{}, notes...)
		noteMu.Unlock()
		writeJSON(w, map[string]any{"notes": out})
	case http.MethodPost:
		var req struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			fail(w, 400, "解析不了请求："+err.Error())
			return
		}
		text := strings.TrimSpace(req.Text)
		if text == "" {
			fail(w, 400, "内容是空的")
			return
		}
		n := Note{ID: newID(), Text: text, Created: time.Now().Unix(), From: clientIP(r)}
		noteMu.Lock()
		notes = append(notes, n)
		err := saveNotes()
		count := len(notes)
		noteMu.Unlock()
		if err != nil {
			fail(w, 500, "存不下："+err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": "记下了，明早第一次碰电脑时发邮件", "count": count, "note": n})
	default:
		fail(w, 405, "只收 GET / POST")
	}
}

// POST /api/morning/delete {"id": "..."} 或 {"ids": [...]} —— 页面上点删除；morning-mail 发完也走这个
func handleMorningDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "只收 POST")
		return
	}
	var req struct {
		ID  string   `json:"id"`
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		fail(w, 400, "解析不了请求："+err.Error())
		return
	}
	drop := map[string]bool{}
	if req.ID != "" {
		drop[req.ID] = true
	}
	for _, id := range req.IDs {
		drop[id] = true
	}
	noteMu.Lock()
	defer noteMu.Unlock()
	kept := notes[:0:0]
	for _, n := range notes {
		if !drop[n.ID] {
			kept = append(kept, n)
		}
	}
	gone := len(notes) - len(kept)
	notes = kept
	if gone > 0 {
		if err := saveNotes(); err != nil {
			fail(w, 500, "存不下："+err.Error())
			return
		}
	}
	writeJSON(w, map[string]any{"deleted": gone, "count": len(notes)})
}
