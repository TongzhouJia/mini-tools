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
// 一个口有 3.0、2.0 两半，两半都断了才真的没电；3.0 那半没起来时只管 2.0。
// 能写这两个开关靠 /etc/udev/rules.d/70-lamp-port.rules，只放开了这一个口。
var lampHalves = []string{
	"/sys/bus/usb/devices/4-2:1.0/4-2-port2",
	"/sys/bus/usb/devices/3-2:1.0/3-2-port2",
}

const lampOffFor = 2 * time.Second

var lampBusy atomic.Bool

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
	var halves []string
	for _, h := range lampHalves {
		if _, err := os.Stat(h + "/device"); err == nil { // 插着 U 盘之类的，断电会丢数据
			lampBusy.Store(false)
			fail(w, 409, "口上不是灯")
			return
		}
		if _, err := os.Stat(h + "/disable"); err == nil {
			halves = append(halves, h)
		}
	}
	cut := false
	for _, h := range halves {
		if err := lampPower(h, false); err != nil {
			log.Printf("关灯：%s 没断成：%v", filepath.Base(h), err)
		} else {
			cut = true
		}
	}
	go func() {
		defer lampBusy.Store(false)
		time.Sleep(lampOffFor)
		for i := len(halves) - 1; i >= 0; i-- {
			if err := lampPower(halves[i], true); err != nil {
				log.Printf("关灯：%s 没开回来：%v", filepath.Base(halves[i]), err)
			}
		}
	}()
	if !cut {
		fail(w, 500, "没断成")
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
