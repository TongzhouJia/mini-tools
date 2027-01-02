package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// 关灯：灯插在笔记本左边的 USB 口上（内置集线器 2 号口），断一下电它就灭。
// 灯是点一下的按钮，来电不会自己亮，所以断完就开回来，口子照样能用。
//
// 一个口有 3.0、2.0 两半，两半都断了才真的没电（12-27 试过，只断 2.0 灯照亮）。
// 3.0 那半断过一次就让它断着，灯有 2.0 那半供电就够：它断电以后死过一回机，少惹它。
// 真又死了也不要紧，它是断着死的，往后每回只开关 2.0 那半，灯照样灭。
// 能写这两个开关靠 /etc/udev/rules.d/70-lamp-port.rules，只放开了这一个口。
var (
	lampSS = "/sys/bus/usb/devices/4-2:1.0/4-2-port2" // 3.0 那半
	lampHS = "/sys/bus/usb/devices/3-2:1.0/3-2-port2" // 2.0 那半

	// 断得太短，灯里的电没放完，它会记着刚才是亮的。六秒是试过灯会灭、来电不亮的。
	lampOffFor = 6 * time.Second

	lampBusy atomic.Bool

	idleCallURL = "http://127.0.0.1:8101/api/lamp"
)

// lampDo 跑一次读或写，最多等两秒：集线器死机时碰它的开关会卡住。
func lampDo(half string, f func(path string) error) error {
	done := make(chan error, 1)
	go func() { done <- f(half + "/disable") }()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		return fmt.Errorf("%s 没应声", filepath.Base(half))
	}
}

func lampPower(half string, on bool) error {
	v := "1"
	if on {
		v = "0"
	}
	return lampDo(half, func(p string) error { return os.WriteFile(p, []byte(v), 0o644) })
}

func lampIsOff(half string) (bool, error) {
	got := make(chan string, 1)
	err := lampDo(half, func(p string) error {
		b, err := os.ReadFile(p)
		got <- strings.TrimSpace(string(b))
		return err
	})
	if err != nil {
		return false, err
	}
	return <-got == "1", nil
}

func handleLamp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "只收 POST")
		return
	}
	if !lampBusy.CompareAndSwap(false, true) { // 连点两下：上一下还没开回来，不用再断
		writeJSON(w, map[string]any{"ok": true})
		return
	}
	code, msg := lampCut()
	if code != 200 {
		lampBusy.Store(false)
		log.Printf("关灯：%s", msg)
		fail(w, code, msg)
		return
	}
	go func() {
		defer lampBusy.Store(false)
		time.Sleep(lampOffFor)
		if err := lampPower(lampHS, true); err != nil {
			log.Printf("关灯：口子没开回来：%v", err)
		}
	}()
	go tellIdleCall()
	writeJSON(w, map[string]any{"ok": true})
}

// tellIdleCall：灯关了就是睡了，告诉「停手叫我」（idle_call）这一趟别叫。它没开就算了。
func tellIdleCall() {
	c := http.Client{Timeout: 2 * time.Second}
	if res, err := c.Post(idleCallURL, "application/json", nil); err == nil {
		res.Body.Close()
	}
}

// lampCut 把两半都断掉。断不全就把 2.0 那半开回来，照实说没断成。
func lampCut() (int, string) {
	for _, h := range []string{lampSS, lampHS} {
		if _, err := os.Stat(h + "/device"); err == nil { // 插着 U 盘之类的，断电会丢数据
			return 409, "那个口上插着别的东西，怕丢数据，没敢断电"
		}
	}
	if err := lampPower(lampHS, false); err != nil {
		return 500, "那个口没断成：" + err.Error()
	}
	if err := lampCutSS(); err != nil {
		log.Printf("关灯：3.0 那半：%v", err)
		lampPower(lampHS, true)
		return 503, "电脑得关机再开一回，灯那个口才断得了电"
	}
	return 200, ""
}

// lampCutSS 让 3.0 那半断着。每回都看它实际断没断：电脑睡醒以后它会自己通上。
func lampCutSS() error {
	if _, err := os.Stat(lampSS + "/disable"); err != nil {
		return err // 整个不见了，这时候它是通着的
	}
	off, err := lampIsOff(lampSS)
	if err == nil && !off {
		if err = lampPower(lampSS, false); err == nil {
			os.WriteFile(lampNote(), []byte(bootID()), 0o644)
		}
	}
	if err != nil {
		// 死机了问不出来。这次开机断过它，那它就是断着死的，不碍事
		if b, _ := os.ReadFile(lampNote()); len(b) > 0 && string(b) == bootID() {
			return nil
		}
	}
	return err
}

func lampNote() string { return filepath.Join(dataDir, "lamp-ss-off") }

func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}
