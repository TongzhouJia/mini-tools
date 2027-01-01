package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const editTable = "\ufeff序号,份,日文,假名,中文,来源,类别\r\n" +
	"141,7,低下,ていか,下降,DCO,汉字词\r\n" +
	"39,7,募る,つのる,\"募集，招募\",必会,和语\r\n" +
	"227,7,つかります,つかります,泡（澡）,必会,和语\r\n" +
	"9,7, 数える ,かぞえる,\"数,点\",必会,和语\r\n"

func editServer(t *testing.T) (*server, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "007.csv")
	if err := os.WriteFile(path, []byte(editTable), 0o664); err != nil {
		t.Fatal(err)
	}
	return &server{dir: dir, data: t.TempDir(), state: map[string]*wordState{}, days: map[string]*dayStat{}}, path
}

func postEdit(s *server, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.handleEdit(rec, httptest.NewRequest(http.MethodPost, "/api/edit", strings.NewReader(body)))
	return rec
}

// 改一张只动那一行，BOM、\r\n、别的行（连里头多的空格）一个字节不变；重新读出来就是改过的。
func TestEditWritesOnlyThatRow(t *testing.T) {
	s, path := editServer(t)
	if rec := postEdit(s, `{"id":"141","zh":" 下降 ","ja":"低下します","kana":"ていかします"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	b, _ := os.ReadFile(path)
	if want := strings.Replace(editTable, "141,7,低下,ていか,下降", "141,7,低下します,ていかします,下降", 1); string(b) != want {
		t.Fatalf("文件不对：\n%q\n要\n%q", b, want)
	}
	if w, _ := s.find("141"); w.Ja != "低下します" || w.Kana != "ていかします" || w.Say != "ていかします" {
		t.Fatalf("重新读出来不对：%+v", w)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o664 {
		t.Fatalf("文件权限变了：%v", fi.Mode())
	}
	log, _ := os.ReadFile(filepath.Join(s.data, "改过的卡片.csv"))
	if !strings.Contains(string(log), ",141,7,下降,低下,ていか,下降,低下します,ていかします") {
		t.Fatalf("没留底：%s", log)
	}
}

// 卡片上换成ます形的（表里是辞书形）：只改中文就别动表里的日文；日文也改了才写进去。
func TestEditKeepsDictionaryFormUnlessChanged(t *testing.T) {
	s, path := editServer(t)
	if rec := postEdit(s, `{"id":"39","zh":"招人, 招募","ja":"募ります","kana":"つのります"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "39,7,募る,つのる,\"招人, 招募\",必会,和语\r\n") {
		t.Fatalf("表里的日文不该动：%s", b)
	}
	if rec := postEdit(s, `{"id":"39","zh":"招人, 招募","ja":"募る","kana":"つのる"}`); rec.Code != 400 {
		t.Fatalf("写回辞书形不顶用，要当场说：%d %s", rec.Code, rec.Body)
	}
	if rec := postEdit(s, `{"id":"39","zh":"招人","ja":"募りました","kana":"つのりました"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if w, _ := s.find("39"); w.Ja != "募りました" || w.Kana != "つのりました" || w.Zh != "招人" {
		t.Fatalf("重新读出来不对：%+v", w)
	}
}

func TestEditKana(t *testing.T) {
	s, path := editServer(t)
	if rec := postEdit(s, `{"id":"227","zh":"泡（澡）","ja":"浸かります","kana":""}`); rec.Code != 400 {
		t.Fatalf("有汉字、假名空着要拦下：%d", rec.Code)
	}
	if b, _ := os.ReadFile(path); string(b) != editTable {
		t.Fatal("拦下了就不该动文件")
	}
	if rec := postEdit(s, `{"id":"227","zh":"泡（澡）","ja":"浸かります","kana":"つかります"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := postEdit(s, `{"id":"227","zh":"泡（澡）","ja":"つかりました","kana":""}`); rec.Code != 200 { // 全是假名：假名那栏跟日文写一样
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "227,7,つかりました,つかりました,泡（澡）") {
		t.Fatalf("%s", b)
	}
}

func TestEditRefuses(t *testing.T) {
	s, path := editServer(t)
	for body, code := range map[string]int{
		`{"id":"141","zh":" ","ja":"低下","kana":"ていか"}`:    400,
		`{"id":"141","zh":"/","ja":"低下","kana":"ていか"}`:    400, // 中文只有斜杠的卡读词表时会被跳过
		`{"id":"141","zh":"下降","ja":"","kana":"ていか"}`:     400,
		`{"id":"999","zh":"下降","ja":"低下","kana":"ていか"}`:   404,
		`{"id":"141","zh":"下降","ja":"低下","kana":"ていか"}`:   200, // 什么都没改
		`{"id":"227","zh":"泡（澡）","ja":"つかります","kana":""}`: 200,
	} {
		if rec := postEdit(s, body); rec.Code != code {
			t.Errorf("%s → %d，要 %d：%s", body, rec.Code, code, rec.Body)
		}
	}
	if b, _ := os.ReadFile(path); string(b) != editTable {
		t.Fatal("这几下都不该动文件")
	}
	if _, err := os.Stat(filepath.Join(s.data, "改过的卡片.csv")); err == nil {
		t.Fatal("没改成的不留底")
	}
}

// 英语那份：英文、变化；没有变化的空着就空着。
func TestEditEnglish(t *testing.T) {
	old := *lang
	*lang = "en"
	defer func() { *lang = old }()
	s, path := editServer(t)
	os.Remove(path)
	path = filepath.Join(s.dir, "001.csv")
	os.WriteFile(path, []byte("\ufeff序号,份,英文,变化,中文,来源\ne9,1,feed,\"fed, fed\",喂,4626\ne10,1,point,,观点,4626"), 0o644)
	if rec := postEdit(s, `{"id":"e10","zh":"观点、要点","ja":"point","kana":""}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if b, _ := os.ReadFile(path); string(b) != "\ufeff序号,份,英文,变化,中文,来源\ne9,1,feed,\"fed, fed\",喂,4626\ne10,1,point,,观点、要点,4626" {
		t.Fatalf("%q", b)
	}
}
