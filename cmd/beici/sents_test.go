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

type sentsOut struct {
	Part, Last, At int
	Sents          []sent
}

func sentField(t *testing.T) (*sents, func(method, url, body string, code int) sentsOut) {
	t.Helper()
	day := *fakeDay
	*fakeDay = "2026-12-30"
	t.Cleanup(func() { *fakeDay = day })
	root := t.TempDir()
	dir, data := filepath.Join(root, "词句/按份拆分"), filepath.Join(root, "beici")
	os.MkdirAll(dir, 0o755)
	os.MkdirAll(data, 0o755)
	head := "\ufeff句号,中文,日文,词,注\n"
	os.WriteFile(filepath.Join(root, "词句/006.csv"), []byte(head+"1,请打开【窗户】。,【窓】を開けてください。,窓,\n2,【嗯】，部长【知道】。,【ええ】、部長は【ご存じです】。,ええ、ご存じです,敬语\n"), 0o644)
	os.WriteFile(filepath.Join(root, "词句/007.csv"), []byte(head+"1,他跑了。,彼は走りました。,走る,\n"), 0o644)
	os.WriteFile(filepath.Join(root, "词句/词序.csv"), []byte("序号\n"), 0o644)
	q, err := newSents(&server{dir: dir, data: data})
	if err != nil {
		t.Fatal(err)
	}
	return q, func(method, url, body string, code int) sentsOut {
		t.Helper()
		w := httptest.NewRecorder()
		q.handle(w, httptest.NewRequest(method, url, strings.NewReader(body)))
		if w.Code != code {
			t.Fatalf("%s %s %s：%d %s", method, url, body, w.Code, w.Body)
		}
		var out sentsOut
		json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
}

func TestSents(t *testing.T) {
	q, call := sentField(t)
	l := call(http.MethodGet, "/api/sents", "", 200)
	if l.Part != 6 || l.Last != 7 || l.At != 0 || len(l.Sents) != 2 || l.Sents[1].Say != "ええ、部長はご存じです。" || l.Sents[1].Note != "敬语" || !strings.Contains(l.Sents[0].Zh, "【窗户】") {
		t.Fatalf("第一回打开：%+v", l)
	}
	call(http.MethodPost, "/api/sents", `{"part":6,"at":1,"no":1,"ok":true}`, 200)
	if l = call(http.MethodGet, "/api/sents", "", 200); l.Part != 6 || l.At != 1 {
		t.Fatalf("该从第 2 句接着：%+v", l)
	}
	call(http.MethodPost, "/api/sents", `{"part":6,"at":2,"no":2,"ok":false}`, 200)
	call(http.MethodPost, "/api/sents", `{"part":6,"at":1,"no":2,"undo":true}`, 200) // 撤回来
	call(http.MethodPost, "/api/sents", `{"part":6,"at":2,"no":2,"ok":true}`, 200)
	if l = call(http.MethodGet, "/api/sents", "", 200); l.Part != 7 || l.At != 0 {
		t.Fatalf("第 6 课过完了，该给第 7 课：%+v", l)
	}
	if l = call(http.MethodGet, "/api/sents?part=6", "", 200); l.Part != 6 || l.At != 2 {
		t.Fatalf("点名要第 6 课：%+v", l)
	}
	call(http.MethodPost, "/api/sents", `{"part":7,"at":1,"no":1,"ok":true}`, 200)
	if l = call(http.MethodGet, "/api/sents", "", 200); l.Part != 7 || l.At != 1 { // 全过完了：停在最后那课
		t.Fatalf("都过完了：%+v", l)
	}
	call(http.MethodGet, "/api/sents?part=9", "", 404)
	call(http.MethodPost, "/api/sents", `{"part":9,"at":1,"no":1}`, 404)
	call(http.MethodPost, "/api/sents", `{"part":6,"at":3,"no":1}`, 400)

	again, err := newSents(q.s) // 重启还在
	if err != nil || again.d.Part != 7 || again.d.At[6] != 2 {
		t.Fatalf("重启丢了：%v %+v", err, again)
	}
	b, _ := os.ReadFile(filepath.Join(q.s.data, "记录/2026-12-30.csv"))
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 6 || !strings.Contains(lines[1], ",句6-1,6,窓を開けてください。,请打开窗户。,句子,看懂了,") || !strings.Contains(lines[3], "句子撤销,,") {
		t.Fatalf("记录不对：\n%s", b)
	}
}

func TestSentsBadFile(t *testing.T) {
	q, _ := sentField(t)
	os.WriteFile(q.path, []byte("{坏了"), 0o644)
	if _, err := newSents(q.s); err == nil {
		t.Fatal("进度读不懂应报错，不能从零开始盖掉")
	}
}
