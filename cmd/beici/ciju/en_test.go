package ciju

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func enFixture(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "词句", "按份拆分"), 0o755)
	w := func(name, body string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte("\ufeff"+body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w("词句/按份拆分/001.csv", "序号,份,英文,变化,中文,来源,类别\ne1,1,solve,,解决,4626,动词\ne2,1,feed,\"fed, fed\",喂,4626,动词\n")
	w("词句/按份拆分/002.csv", "序号,份,英文,变化,中文,来源,类别\ne21,2,online,,在网上,4626,副词\n")
	w("词句/001.csv", "句号,步,中文,英文,词,注\n"+
		"1,1,我们【解决】了问题。,We 【solved】 the problem.,solve,\n"+
		"2,2,我们〔昨天〕【解决】了问题。,We 【solved】 the problem 〔yesterday〕.,solve,\n"+
		"3,1,我【喂】了猫。,I 【fed】 the cat.,feed,\n"+
		"4,混,请别【喂】鸟。,Please don't 【feed】 the birds.,feed,\n"+
		"5,混,光说【解决】不了问题。,\"Talking won't 【solve】 it, OK?\",solve,\n")
	w("词句/接法.csv", "份,接法,一句话,例句中文,例句英文\n1,挂到句尾,先地点后时间。,我昨晚遇见了她。,I met her last night.\n")
	cfg = Config{Dir: root, Data: filepath.Join(root, "data")}
}

// 整课都印；还没写到的课给空的、不报错。
func TestEnPick(t *testing.T) {
	enFixture(t)
	rows, size, err := enPick(1)
	if err != nil || size != 2 || len(rows) != 5 {
		t.Fatalf("要 2 个词 5 句，得到 %d 个词 %d 句 err=%v", size, len(rows), err)
	}
	rows, size, err = enPick(2)
	if err != nil || len(rows) != 0 || size != 1 {
		t.Fatalf("第 2 课没写句子，该给空的：%d 句 %d 个词 %v", len(rows), size, err)
	}
}

func TestEnPage(t *testing.T) {
	enFixture(t)
	rows, _, _ := enPick(1)
	h := enPage(1, enHow(1), rows)
	for _, want := range []string{"英语词句 · 第 1 课", "今天往上接：挂到句尾", "<b>solved</b>", "<u>yesterday</u>", "换个场景", `<tr class="s2">`} {
		if !strings.Contains(h, want) {
			t.Fatalf("页面里没有 %q", want)
		}
	}
	if n := strings.Count(h, "换个场景"); n != 1 {
		t.Fatalf("「换个场景」要出一回，出了 %d 回", n)
	}
	if a, b := strings.Count(h, "<tbody"), strings.Count(h, "</tbody>"); a != b {
		t.Fatalf("tbody 开 %d 关 %d", a, b)
	}
	if enHow(99) != nil {
		t.Fatal("没有的课不该有接法")
	}
}
