package ciju

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 三个词：solve、feed 是第 1 批（考过了），online 还在攒。
func enFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "词句", "按份拆分"), 0o755)
	w := func(name, body string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w("词句/按份拆分/001.csv", "\ufeff序号,份,英文,变化,中文,来源\ne1,1,solve,,解决,4626\ne2,1,feed,\"fed, fed\",喂,4626\n")
	w("词句/按份拆分/002.csv", "\ufeff序号,份,英文,变化,中文,来源\ne21,2,online,,在网上,4626\n")
	w("state.json", `{"words":{"e1":{"status":"learning","first":"2026-12-22","batch":1},"e2":{"status":"learning","first":"2026-12-22","batch":1},"e21":{"status":"learning","first":"2026-12-23","batch":2},"e9":{"status":"known"}},"sealed":1}`)
	cfg = Config{Dir: root, Beici: filepath.Join(root, "state.json"), Data: filepath.Join(root, "data"), Out: filepath.Join(root, "词句"),
		Model: "x", Printer: "不存在的打印机", Printed: filepath.Join(root, "打印过的")}
	return root
}

const (
	goodSolve = `solve|1|我们【解决】了问题。|We 【solved】 the problem.|
solve|2|我们〔昨天〕【解决】了问题。|We 【solved】 the problem 〔yesterday〕.|
solve|3|我们昨天〔在办公室〕【解决】了问题。|We 【solved】 the problem 〔in the office〕 yesterday.|先地点后时间
solve|混|光说【解决】不了问题。|Talking won’t 【solve】 it， OK？|`
	goodFeed = `feed|1|我【喂】了猫。|I 【fed】 the cat.|
feed|2|我〔在厨房〕【喂】了猫。|I 【fed】 the cat 〔in the kitchen〕.|
feed|3|我〔今天早上〕在厨房【喂】了猫。|I 【fed】 the cat in the kitchen 〔this morning〕.|
feed|混|请别【喂】鸟。|Please don't 【feed】 the birds.|`
)

func TestEnBatches(t *testing.T) {
	enFixture(t)
	bs, err := enBatches()
	if err != nil || len(bs) != 1 || bs[0].No != 1 || len(bs[0].Words) != 2 || bs[0].Words[0].En != "solve" || bs[0].Day != "2026-12-22" {
		t.Fatalf("该只有第 1 批（solve、feed），还在攒的不算：%+v %v", bs, err)
	}
	// 攒来的词在 生词插队.csv 里，跟着哪批背的就算哪批；临时文件不认
	deck := filepath.Join(cfg.Dir, "词句", "按份拆分")
	row := "序号,份,英文,变化,中文,来源\ns001,1,throughput,,吞吐量,攒词\n"
	os.WriteFile(filepath.Join(deck, "生词插队.csv"), []byte(row), 0o644)
	os.WriteFile(filepath.Join(deck, "_旧的.csv"), []byte(strings.Replace(row, "throughput", "old", 1)), 0o644)
	b, _ := os.ReadFile(cfg.Beici)
	os.WriteFile(cfg.Beici, bytes.Replace(b, []byte(`"e9":`), []byte(`"s001":{"status":"learning","first":"2026-12-22","batch":1},"e9":`), 1), 0o644)
	if bs, err := enBatches(); err != nil || len(bs) != 1 || len(bs[0].Words) != 3 || bs[0].Words[2].En != "throughput" {
		t.Fatalf("攒来的 throughput 该在第 1 批里：%+v %v", bs, err)
	}
	cfg.Beici = filepath.Join(cfg.Dir, "没有.json")
	if bs, err := enBatches(); err != nil || len(bs) != 0 {
		t.Fatalf("还没有进度该是空的：%+v %v", bs, err)
	}
}

func TestParseEn(t *testing.T) {
	ws := []enWord{{"e1", "solve", "解决"}, {"e2", "feed", "喂"}}
	ok, why := parseEn("```\n词|步|中文|英文|注\n"+goodSolve+"\n\n"+strings.ToUpper("feed")+goodFeed[4:]+"\n```", ws)
	if len(ok) != 2 || len(why) != 0 {
		t.Fatalf("两个都该合格：%v", why)
	}
	if got := ok["e1"][3].En; got != "Talking won't 【solve】 it, OK?" {
		t.Fatalf("全角标点、弯引号没换干净：%q", got)
	}
	for name, bad := range map[string]string{
		"少一句":      strings.Join(strings.Split(goodFeed, "\n")[:3], "\n"),
		"步 2 改了说法": strings.Replace(goodFeed, "I 【fed】 the cat 〔in", "I 【fed】 my cat 〔in", 1),
		"步 3 没接东西": strings.Replace(goodFeed, "in the kitchen 〔this morning〕", "〔in the kitchen〕", 1),
		"没括新接的":    strings.Replace(goodFeed, "〔in the kitchen〕", "in the kitchen", 1),
		"括错了词":     strings.Replace(goodFeed, "【feed】 the birds", "feed the 【birds】", 1),
		"括号不配对":    strings.Replace(goodFeed, "【喂】鸟", "【喂鸟", 1),
		"混句里有〔〕":   strings.Replace(goodFeed, "the birds.", "〔the birds〕.", 1),
	} {
		if bad == goodFeed {
			t.Fatalf("%s：例子没改成", name)
		}
		if ok, why := parseEn(bad, ws[1:]); len(ok) != 0 || why["e2"] == "" {
			t.Fatalf("%s：该不合格，却收了", name)
		}
	}
}

func TestEnOrderAndPage(t *testing.T) {
	enFixture(t)
	bs, _ := enBatches()
	got, _ := parseEn(goodSolve+"\n"+goodFeed, bs[0].Words)
	rows := enOrder(bs[0], got)
	if len(rows) != 8 || rows[0].Word != "solve" || rows[3].Word != "feed" || rows[6].Step != "混" || rows[7].Step != "混" {
		t.Fatalf("顺序不对：%+v", rows)
	}
	page := enPage("英语词句 · 第 1 批", "12-22", 2, rows)
	for _, want := range []string{"英语词句 · 第 1 批", "12-22 背的 2 个词，8 句", "<b>solved</b>", "<u>yesterday</u>", `<tr class="s2">`} {
		if !strings.Contains(page, want) {
			t.Fatalf("页面里没有 %q", want)
		}
	}
	if n := strings.Count(page, "换个场景"); n != 1 {
		t.Fatalf("「换个场景」要出一回，出了 %d 回", n)
	}
	if a, b := strings.Count(page, "<tbody"), strings.Count(page, "</tbody>"); a != b {
		t.Fatalf("tbody 开 %d 关 %d", a, b)
	}
}

func TestEnPrompt(t *testing.T) {
	enFixture(t)
	p := enPrompt([]enWord{{"e1", "solve", "解决"}})
	for _, want := range []string{"给下面 1 个词写句子", "一共 4 句", "- solve：解决"} {
		if !strings.Contains(p, want) {
			t.Fatalf("提示里没有 %q：\n%s", want, p)
		}
	}
	if strings.Contains(p, "{{") || strings.Contains(p, "<no value>") {
		t.Fatal("模板没填满")
	}
}

// 假的 agy：头一回把 feed 写坏，第二回只该再要 feed。出完是 8 句、有 PDF、没进「打印过的」；再出一次存成 001_2。
func TestRunEn(t *testing.T) {
	if _, err := exec.LookPath("chromium"); err != nil {
		t.Skip("没有 chromium")
	}
	root := enFixture(t)
	os.WriteFile(filepath.Join(root, "good"), []byte(goodSolve+"\n"+goodFeed+"\n"), 0o644)
	os.WriteFile(filepath.Join(root, "bad"), []byte(goodSolve+"\n"+strings.Replace(goodFeed, "〔in the kitchen〕", "in the kitchen", 1)+"\n"), 0o644)
	cfg.Agy = filepath.Join(root, "agy")
	os.WriteFile(cfg.Agy, []byte("#!/bin/sh\ncase \"$2\" in *'- solve'*) cat '"+root+"/bad';; *) cat '"+root+"/good';; esac\n"), 0o755)
	run := func(parts ...int) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"parts": parts})
		rec := httptest.NewRecorder()
		apiRunEn(rec, httptest.NewRequest(http.MethodPost, "/api/ciju/run", bytes.NewReader(body)))
		return rec
	}
	if rec := run(1, 2); rec.Code != 400 {
		t.Fatalf("第 2 批还在攒，该整个拒掉：%d %s", rec.Code, rec.Body)
	}
	for _, name := range []string{"001", "001_2"} {
		rec := run(1)
		var js []job
		if err := json.Unmarshal(rec.Body.Bytes(), &js); err != nil || len(js) != 1 {
			t.Fatalf("没开起来：%d %s", rec.Code, rec.Body)
		}
		var j job
		for i := 0; i < 300; i++ {
			mu.Lock()
			for _, x := range jobs {
				if x.ID == js[0].ID {
					j = *x
				}
			}
			mu.Unlock()
			if j.State != "running" {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if j.State != "done" || j.PDF != name || !strings.Contains(j.Msg, "8 句") {
			t.Fatalf("没出好：%+v", j)
		}
		if _, err := os.Stat(filepath.Join(root, "词句", "打印", name+".pdf")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(cfg.Printed); !os.IsNotExist(err) {
		t.Fatal("没打印不该往「打印过的」存")
	}
	second, _ := filepath.Glob(filepath.Join(cfg.Data, "*", "prompt2.txt"))
	if len(second) != 2 {
		t.Fatalf("两回都该重要一次 feed，实际 %d 次", len(second))
	}
	if b, _ := os.ReadFile(second[0]); strings.Contains(string(b), "- solve") || !strings.Contains(string(b), "- feed：喂") {
		t.Fatal("第二回只该要没合格的那个词")
	}
	rec := httptest.NewRecorder()
	apiLessonsEn(rec, httptest.NewRequest("GET", "/api/ciju/lessons", nil))
	var L struct {
		Lessons []enLesson
		Next    int
		Outputs []output
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &L); err != nil || len(L.Lessons) != 1 || L.Lessons[0].Done != 2 || L.Next != 0 || len(L.Outputs) != 2 {
		t.Fatalf("列表不对：%s %v", rec.Body, err)
	}
}
