package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 拿临时文件装成两半边的开关；「死机」用没人接的管道装：一读一写都卡住。
func lampFake(t *testing.T) (ss, hs string) {
	d := t.TempDir()
	dataDir = d
	lampSS, lampHS = filepath.Join(d, "ss"), filepath.Join(d, "hs")
	lampOffFor = 30 * time.Millisecond
	lampBusy.Store(false)
	for _, h := range []string{lampSS, lampHS} {
		os.Mkdir(h, 0o755)
		os.WriteFile(h+"/disable", []byte("0\n"), 0o644)
	}
	return lampSS + "/disable", lampHS + "/disable"
}

func press() int {
	w := httptest.NewRecorder()
	handleLamp(w, httptest.NewRequest(http.MethodPost, "/api/lamp", nil))
	return w.Code
}

func val(p string) string { b, _ := os.ReadFile(p); return strings.TrimSpace(string(b)) }

func hang(t *testing.T, p string) {
	os.Remove(p)
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLampManyTimes(t *testing.T) {
	ss, hs := lampFake(t)
	for i := 1; i <= 5; i++ {
		if c := press(); c != 200 || val(ss) != "1" || val(hs) != "1" {
			t.Fatalf("第 %d 回：%d ss=%s hs=%s", i, c, val(ss), val(hs))
		}
		time.Sleep(60 * time.Millisecond)
		if val(hs) != "0" || val(ss) != "1" {
			t.Fatalf("第 %d 回没开回来：ss=%s hs=%s", i, val(ss), val(hs))
		}
	}
}

func TestLampAfterHang(t *testing.T) {
	ss, hs := lampFake(t)
	if press() != 200 {
		t.Fatal("头一回就没成")
	}
	time.Sleep(60 * time.Millisecond)
	hang(t, ss) // 头一回断完它死机了
	for i := 2; i <= 3; i++ {
		if c := press(); c != 200 || val(hs) != "1" {
			t.Fatalf("死机后第 %d 回：%d hs=%s", i, c, val(hs))
		}
		time.Sleep(60 * time.Millisecond)
	}
}

func TestLampAfterSleep(t *testing.T) {
	ss, _ := lampFake(t)
	press()
	time.Sleep(60 * time.Millisecond)
	os.WriteFile(ss, []byte("0\n"), 0o644) // 电脑睡醒，它自己又通上了
	if c := press(); c != 200 || val(ss) != "1" {
		t.Fatalf("睡醒以后：%d ss=%s", c, val(ss))
	}
}

func TestLampHonest(t *testing.T) {
	ss, hs := lampFake(t)
	hang(t, ss) // 没断过就死机：灯断不了，得照实说，还得把 2.0 开回来
	if c := press(); c != 503 || val(hs) != "0" {
		t.Fatalf("%d hs=%s", c, val(hs))
	}
	ss, hs = lampFake(t)
	os.Mkdir(filepath.Dir(hs)+"/device", 0o755) // 插着 U 盘
	if c := press(); c != 409 || val(hs) != "0" || val(ss) != "0" {
		t.Fatalf("%d hs=%s ss=%s", c, val(hs), val(ss))
	}
}
