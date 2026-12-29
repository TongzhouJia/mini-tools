package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStudyDayRollsOverAt4am(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	if got := studyDay(time.Date(2026, 12, 14, 3, 59, 0, 0, loc)); got != "2026-12-13" {
		t.Fatalf("凌晨 3:59 应算前一天，得到 %s", got)
	}
	if got := studyDay(time.Date(2026, 12, 14, 4, 0, 0, 0, loc)); got != "2026-12-14" {
		t.Fatalf("4:00 应算当天，得到 %s", got)
	}
}

// 一直想得起来：第 2、4、8、16、32 天各考一次（学的那天算第 1 天），第五次想起来就毕业。
func TestLadderAllCorrect(t *testing.T) {
	ws := startLearning("2026-12-13")
	want := []string{"2026-12-14", "2026-12-16", "2026-12-20", "2026-12-28", "2027-01-13"}
	for i, day := range want {
		if ws.Due != day {
			t.Fatalf("第 %d 次复习应在 %s，排的是 %s", i+1, day, ws.Due)
		}
		ws = applyReview(ws, true, day)
	}
	if ws.Status != stDone || ws.Due != "" {
		t.Fatalf("五格都过了应毕业，得到 %+v", ws)
	}
	if ws.Reviews != 5 || ws.Lapses != 0 {
		t.Fatalf("复习次数不对：%+v", ws)
	}
}

// 没想起来：回到第 0 格、明天再考，然后从头往后挪。
func TestLapseGoesBackToTomorrow(t *testing.T) {
	ws := startLearning("2026-12-13")
	ws = applyReview(ws, true, "2026-12-14")  // → 隔 2 天
	ws = applyReview(ws, true, "2026-12-16")  // → 隔 4 天
	ws = applyReview(ws, false, "2026-12-20") // 忘了
	if ws.Level != 0 || ws.Due != "2026-12-21" || ws.Lapses != 1 || ws.Status != stLearning {
		t.Fatalf("忘了应回到明天：%+v", ws)
	}
	ws = applyReview(ws, true, "2026-12-21")
	if ws.Level != 1 || ws.Due != "2026-12-23" {
		t.Fatalf("忘了以后想起来应隔 2 天：%+v", ws)
	}
}

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	csvText := "\ufeff序号,份,日文,假名,中文,来源,类别,出几回\n" +
		"41,3,卓球,たっきゅう,乒乓球,必会汉字,汉字词,2\n" +
		"42,3,～中に,～中に,/,必会,和语,3\n" +
		"43,3,メール,メール,邮件,必会,片假名,3\n"
	if err := os.WriteFile(filepath.Join(dir, "003.csv"), []byte(csvText), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, skipped, err := loadWords(dir)
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 1 || len(ws) != 2 {
		t.Fatalf("应读到 2 个、跳过 1 个没中文的，得到 %d 个、跳过 %d", len(ws), skipped)
	}
	if ws[0].ID != "41" || ws[0].Part != 3 || ws[0].Kana != "たっきゅう" || ws[0].Cat != "汉字词" {
		t.Fatalf("第一行读错了：%+v", ws[0])
	}
	if ws[1].Ja != "メール" || ws[1].Kana != "" {
		t.Fatalf("假名跟日文一样时应留空：%+v", ws[1])
	}
}

// 对照表本身：每行都换成了ます形（関連 那行是修读音，不算）。
func TestMasuTable(t *testing.T) {
	if len(masuForms) < 400 {
		t.Fatalf("对照表只有 %d 行", len(masuForms))
	}
	for id, m := range masuForms {
		if id == "2994" {
			continue
		}
		if !strings.HasSuffix(m.ja, "ます") || (m.kana != "" && !strings.HasSuffix(m.kana, "ます")) || m.orig == m.ja {
			t.Errorf("%s：%s → %s（%s）不像ます形", id, m.orig, m.ja, m.kana)
		}
	}
}

// 读词表时辞书形换成ます形，念的也跟着换；原日文对不上的照原样。
func TestLoadFileUsesMasu(t *testing.T) {
	dir := t.TempDir()
	csvText := "序号,份,日文,假名,中文\n" +
		"39,2,募る,つのる,募集，征募，招募\n" +
		"104,5,おごる,おごる,请客\n" +
		"29,2,別れたい,わかれたい,不对照的\n" +
		"27,2,待ちます,まちます,等待\n"
	if err := os.WriteFile(filepath.Join(dir, "002.csv"), []byte(csvText), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, _, err := loadWords(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]word{}
	for _, w := range ws {
		got[w.ID] = w
	}
	if w := got["39"]; w.Ja != "募ります" || w.Kana != "つのります" || w.Say != "つのります" {
		t.Fatalf("募る 应显示成 募ります：%+v", w)
	}
	if w := got["104"]; w.Ja != "おごります" || w.Kana != "" || w.Say != "おごります" {
		t.Fatalf("おごる 应显示成 おごります、假名留空：%+v", w)
	}
	if w := got["29"]; w.Ja != "別れたい" {
		t.Fatalf("原日文对不上应照原样：%+v", w)
	}
	if w := got["27"]; w.Ja != "待ちます" {
		t.Fatalf("本来就是ます形的不动：%+v", w)
	}
}

// 英语词表：表头是 英文、变化；变化只显示不念。
func TestLoadFileEnglish(t *testing.T) {
	dir := t.TempDir()
	csvText := "\ufeff序号,份,英文,变化,中文,来源,类别\n" +
		"e9,1,feed,\"fed, fed\",喂（猫、孩子）,4626,动词\n" +
		"e10,1,be supposed to,,（按规矩）应该……,4626,短语\n"
	if err := os.WriteFile(filepath.Join(dir, "001.csv"), []byte(csvText), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, skipped, err := loadWords(dir)
	if err != nil || skipped != 0 || len(ws) != 2 {
		t.Fatalf("要 2 个词，得到 %d 个（跳过 %d，%v）", len(ws), skipped, err)
	}
	if w := ws[0]; w.Ja != "feed" || w.Kana != "fed, fed" || w.Say != "feed" || w.Part != 1 || w.Cat != "动词" {
		t.Fatalf("feed 读错了：%+v", w)
	}
	if w := ws[1]; w.Say != "be supposed to" || w.Kana != "" {
		t.Fatalf("be supposed to 读错了：%+v", w)
	}
}

func TestVoiceLang(t *testing.T) {
	for v, want := range map[string]string{"ja-JP-Chirp3-HD-Achernar": "ja-JP", "en-US-Chirp3-HD-Achernar": "en-US"} {
		if got := voiceLang(v); got != want {
			t.Fatalf("%s → %s，要 %s", v, got, want)
		}
	}
}

// 页面里那行 const LANG 是服务端换语言的抓手，改页面时别弄没了。
func TestPageHasLangSwitch(t *testing.T) {
	if strings.Count(string(indexHTML), "const LANG = 'ja';") != 1 {
		t.Fatal("index.html 里要正好有一行 const LANG = 'ja';")
	}
}

// 英语过新词不按课停：跨课给一长串没过的，过了的不再给；首页要报对第几个、今天攒了几个生词。
func TestEnglishStream(t *testing.T) {
	defer func(l, d string) { *lang, *fakeDay = l, d }(*lang, *fakeDay)
	*lang, *fakeDay = "en", "2026-12-22"
	dir := t.TempDir()
	head := "序号,份,英文,变化,中文,来源\n"
	os.WriteFile(filepath.Join(dir, "001.csv"), []byte(head+"e1,1,point,,意义,4626\ne4,1,solve,,解决,4626\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "002.csv"), []byte(head+"e21,2,online,,在网上,4626\ne22,2,ancient,,古老的,4626\n"), 0o644)
	learn := startLearning("2026-12-22")
	s := &server{dir: dir, data: t.TempDir(), days: map[string]*dayStat{},
		state: map[string]*wordState{"e1": {Status: stKnown, First: "2026-12-22"}, "e21": &learn}}
	var L struct{ Words []word }
	rec := httptest.NewRecorder()
	s.handleLesson(rec, httptest.NewRequest("GET", "/api/lesson", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &L); err != nil || len(L.Words) != 2 || L.Words[0].ID != "e4" || L.Words[1].ID != "e22" {
		t.Fatalf("该跨课给 e4、e22：%s（%v）", rec.Body, err)
	}
	if L.Words[0].No != 2 || L.Words[1].No != 4 {
		t.Fatalf("排第几不对：%+v", L.Words)
	}
	// 跳到第 4 个：从它往后，前面没过的接在后面
	rec = httptest.NewRecorder()
	s.handleFrom(rec, httptest.NewRequest("POST", "/api/from", strings.NewReader(`{"no":4}`)))
	if rec.Code != 200 || s.from != 4 {
		t.Fatalf("跳不过去：%d %s", rec.Code, rec.Body)
	}
	words, _ := s.words()
	if u := unseen(words, s.state, s.from); len(u) != 2 || u[0].ID != "e22" || u[1].ID != "e4" {
		t.Fatalf("跳到第 4 个，该先给 e22 再给 e4：%+v", u)
	}
	rec = httptest.NewRecorder()
	s.handleFrom(rec, httptest.NewRequest("POST", "/api/from", strings.NewReader(`{"no":5}`)))
	if rec.Code != 400 || s.from != 4 {
		t.Fatalf("一共 4 个词，填 5 该报错：%d", rec.Code)
	}
	s.from = 0
	var H struct {
		TodayWords int
		Next       struct{ No int }
	}
	rec = httptest.NewRecorder()
	s.handleHome(rec, httptest.NewRequest("GET", "/api/home", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &H); err != nil || H.TodayWords != 1 || H.Next.No != 2 {
		t.Fatalf("首页该是今天 1 个生词、从第 2 个接着：%s（%v）", rec.Body, err)
	}
}

// 日语一课过到一半退出去：再进来，今天标了「要学」的要带回来一块考两轮；以前学的、完全会的不带。
func TestLessonResumeKeepsLearned(t *testing.T) {
	defer func(l, d string) { *lang, *fakeDay = l, d }(*lang, *fakeDay)
	*lang, *fakeDay = "ja", "2026-12-29"
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "006.csv"), []byte("序号,份,日文,假名,中文,来源,类别\n"+
		"1,6,電気,でんき,电灯,必会,汉字词\n2,6,鞄,かばん,包,必会,汉字词\n3,6,消します,けします,关掉,必会,训读\n4,6,来ます,きます,来,必会,训读\n"), 0o644)
	now, before := startLearning("2026-12-29"), startLearning("2026-12-23")
	s := &server{dir: dir, data: t.TempDir(), days: map[string]*dayStat{},
		state: map[string]*wordState{"1": &now, "2": {Status: stKnown, First: "2026-12-29"}, "3": &before}}
	var L struct{ Words, Pool []word }
	rec := httptest.NewRecorder()
	s.handleLesson(rec, httptest.NewRequest("GET", "/api/lesson", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &L); err != nil || len(L.Words) != 1 || L.Words[0].ID != "4" || len(L.Pool) != 1 || L.Pool[0].ID != "1" {
		t.Fatalf("该接着过 4、把 1 带回来考：%s（%v）", rec.Body, err)
	}
}

// 英语攒批：标了不会的归正在攒的那批；退出去再进来接着攒；一开始考第 1 轮就封口，再攒的归下一批。
func TestEnglishBatches(t *testing.T) {
	defer func(l, d string) { *lang, *fakeDay = l, d }(*lang, *fakeDay)
	*lang, *fakeDay = "en", "2026-12-22"
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "001.csv"), []byte("序号,份,英文,变化,中文,来源\n"+
		"e1,1,point,,意义,4626\ne2,1,feed,,喂,4626\ne3,1,adapt,,适应,4626\ne4,1,adopt,,采用,4626\n"), 0o644)
	s := &server{dir: dir, data: t.TempDir(), days: map[string]*dayStat{}, state: map[string]*wordState{}}
	post := func(h http.HandlerFunc, body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("%s → %d %s", body, rec.Code, rec.Body)
		}
	}
	pool := func() (ids string) {
		t.Helper()
		var L struct{ Pool []word }
		rec := httptest.NewRecorder()
		s.handleLesson(rec, httptest.NewRequest("GET", "/api/lesson", nil))
		if err := json.Unmarshal(rec.Body.Bytes(), &L); err != nil {
			t.Fatal(err)
		}
		for _, w := range L.Pool {
			ids += w.ID + " "
		}
		return ids
	}
	post(s.handleMark, `{"id":"e1","action":"known"}`)
	post(s.handleMark, `{"id":"e2","action":"learn"}`)
	post(s.handleMark, `{"id":"e3","action":"learn"}`)
	if got := pool(); got != "e2 e3 " {
		t.Fatalf("攒到一半该是 e2 e3，拿到 %q", got)
	}
	post(s.handleUndo, `{"id":"e3"}`)
	if got := pool(); got != "e2 " {
		t.Fatalf("撤销以后只剩 e2，拿到 %q", got)
	}
	post(s.handleMark, `{"id":"e3","action":"learn"}`)
	post(s.handleAnswer, `{"id":"e3","ok":true,"step":"round1"}`)
	post(s.handleAnswer, `{"id":"e2","ok":false,"step":"round1"}`)
	if got := pool(); got != "" || s.sealed != 1 {
		t.Fatalf("考上了就该封口：pool=%q sealed=%d", got, s.sealed)
	}
	post(s.handleMark, `{"id":"e4","action":"learn"}`)
	rec := httptest.NewRecorder()
	s.handleHome(rec, httptest.NewRequest("GET", "/api/home", nil))
	var H struct{ Pool, TodayWords int }
	if err := json.Unmarshal(rec.Body.Bytes(), &H); err != nil || H.Pool != 1 || H.TodayWords != 3 {
		t.Fatalf("首页该是正攒着 1 个、今天 3 个：%s（%v）", rec.Body, err)
	}
	if s.state["e2"].Batch != 1 || s.state["e3"].Batch != 1 || s.state["e4"].Batch != 2 {
		t.Fatalf("批次不对：%+v %+v %+v", s.state["e2"], s.state["e3"], s.state["e4"])
	}
	again := &server{dir: dir, data: s.data} // 重启以后还认得
	if err := again.load(); err != nil || again.sealed != 1 || again.state["e4"].Batch != 2 {
		t.Fatalf("重启丢了批次：sealed=%d err=%v", again.sealed, err)
	}
}
