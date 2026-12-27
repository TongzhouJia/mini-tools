package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// 关灯：灯插在笔记本左边的 USB 口上（内置集线器 2 号口），断一下电它就灭。
// 灯是点一下的按钮，来电不会自己亮，所以断完就开回来，口子照样能用。
//
// 一个口有 3.0、2.0 两半，两半都断了才真的没电（12-27 试过，只断 2.0 灯照亮）。
// 3.0 那半边断过一次就让它一直断着：它反复开关会死机，灯有 2.0 那半供电就够。
// 能写这两个开关靠 /etc/udev/rules.d/70-lamp-port.rules，只放开了这一个口。
const (
	lampSS = "/sys/bus/usb/devices/4-2:1.0/4-2-port2" // 3.0 那半
	lampHS = "/sys/bus/usb/devices/3-2:1.0/3-2-port2" // 2.0 那半

	// 断得太短，灯里的电没放完，它会记着刚才是亮的。六秒是试过灯会灭、来电不亮的。
	lampOffFor = 6 * time.Second
)

var (
	lampBusy  atomic.Bool
	lampSSOff atomic.Bool // 3.0 那半这次开机以来断过了
)

// lampPower 开或关半个口。集线器死机时这一写会卡住，所以最多等三秒。
func lampPower(half string, on bool) error {
	v := "1"
	if on {
		v = "0"
	}
	done := make(chan error, 1)
	go func() { done <- os.WriteFile(half+"/disable", []byte(v), 0o644) }()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		return fmt.Errorf("%s 三秒没应声", filepath.Base(half))
	}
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
	writeJSON(w, map[string]any{"ok": true})
}

// lampCut 把两半都断掉。断不全就把断了的开回来，照实说没断成。
func lampCut() (int, string) {
	for _, h := range []string{lampSS, lampHS} {
		if _, err := os.Stat(h + "/device"); err == nil { // 插着 U 盘之类的，断电会丢数据
			return 409, "那个口上插着别的东西，怕丢数据，没敢断电"
		}
	}
	if !lampSSOff.Load() {
		if _, err := os.Stat(lampSS + "/disable"); err != nil {
			return 503, "电脑得关机再开一回，灯那个口才断得了电"
		}
		if err := lampPower(lampSS, false); err != nil {
			return 500, "3.0 那半边没断成：" + err.Error()
		}
		lampSSOff.Store(true)
	}
	if err := lampPower(lampHS, false); err != nil {
		return 500, "2.0 那半边没断成：" + err.Error()
	}
	return 200, ""
}
