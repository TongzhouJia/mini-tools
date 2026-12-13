package main

import (
	"os"
	"path/filepath"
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
