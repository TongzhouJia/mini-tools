package ciju

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// 假的 agy：不连 Gemini，直接吐两句 CSV。勾两课、只出题不打印，两课都该出好 PDF、都不进「打印过的」。
func TestRunTwoLessonsNoPrint(t *testing.T) {
	if _, err := exec.LookPath("chromium"); err != nil {
		t.Skip("没有 chromium")
	}
	root := t.TempDir()
	split := filepath.Join(root, "日语", "词句", "按份拆分")
	os.MkdirAll(split, 0o755)
	for _, f := range []string{"001.csv", "002.csv"} {
		os.WriteFile(filepath.Join(split, f), []byte("序号,份,日文,假名,中文\n1,1,食べます,たべます,吃\n2,1,飲みます,のみます,喝\n"), 0o644)
	}
	agy := filepath.Join(root, "agy")
	os.WriteFile(agy, []byte("#!/bin/sh\nprintf '句号,中文,日文,词,注\\n1,我【吃】饭。,ご飯を【食べます】。,食べます,\\n2,我【喝】水。,水を【飲みます】。,飲みます,\\n'\n"), 0o755)
	cfg = Config{Dir: filepath.Join(root, "日语"), Beici: filepath.Join(root, "none.json"), Model: "x", Agy: agy,
		Printer: "不存在的打印机", Printed: filepath.Join(root, "打印过的"), Data: filepath.Join(root, "data")}

	body, _ := json.Marshal(map[string]any{"parts": []int{1, 2}, "count": 2, "print": false})
	rec := httptest.NewRecorder()
	apiRun(rec, httptest.NewRequest(http.MethodPost, "/api/ciju/run", bytes.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("run → %d %s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		mu.Lock()
		running := 0
		for _, j := range jobs {
			if j.State == "running" {
				running++
			}
		}
		mu.Unlock()
		if running == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("一分钟还没出完")
		}
		time.Sleep(200 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(jobs) != 2 {
		t.Fatalf("要开 2 个，开了 %d 个", len(jobs))
	}
	for _, j := range jobs {
		if j.State != "done" || j.Print || j.PDF == "" {
			t.Fatalf("第 %d 课：state=%s print=%v pdf=%q msg=%s", j.Part, j.State, j.Print, j.PDF, j.Msg)
		}
		if _, err := os.Stat(filepath.Join(pdfDir(), j.PDF+".pdf")); err != nil {
			t.Fatalf("第 %d 课没有 PDF：%v", j.Part, err)
		}
	}
	if _, err := os.Stat(cfg.Printed); !os.IsNotExist(err) {
		t.Fatalf("只出题不该往「打印过的」存快照")
	}
}

// 一课不行就一课都不开。
func TestRunRejectsWholeBatch(t *testing.T) {
	root := t.TempDir()
	split := filepath.Join(root, "日语", "词句", "按份拆分")
	os.MkdirAll(split, 0o755)
	os.WriteFile(filepath.Join(split, "001.csv"), []byte("序号,份,日文,假名,中文\n1,1,食べます,たべます,吃\n2,1,飲みます,のみます,喝\n"), 0o644)
	cfg = Config{Dir: filepath.Join(root, "日语"), Beici: filepath.Join(root, "none.json"), Data: filepath.Join(root, "data")}
	mu.Lock()
	before := len(jobs)
	mu.Unlock()
	body, _ := json.Marshal(map[string]any{"parts": []int{1, 9}, "count": 5, "print": true})
	rec := httptest.NewRecorder()
	apiRun(rec, httptest.NewRequest(http.MethodPost, "/api/ciju/run", bytes.NewReader(body)))
	if rec.Code != 400 {
		t.Fatalf("第 9 课不存在，该 400，拿到 %d", rec.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(jobs) != before {
		t.Fatalf("不该开任何一课")
	}
}
