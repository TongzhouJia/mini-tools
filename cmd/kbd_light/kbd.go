package main

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// asusd 自己会把颜色记在这儿，所以不用另存一份。
	kbdConf   = "/etc/asusd/aura_tuf.ron"
	kbdBright = "/sys/class/leds/asus::kbd_backlight/brightness"
)

var (
	kbdMu     sync.Mutex
	kbdHex    = regexp.MustCompile(`^[0-9a-f]{6}$`)
	kbdStatic = regexp.MustCompile(`(?s)Static: \(.*?colour1: \(\s*r: (\d+),\s*g: (\d+),\s*b: (\d+)`)
)

func parseKbdColor(conf string) (string, error) {
	m := kbdStatic.FindStringSubmatch(conf)
	if m == nil {
		return "", fmt.Errorf("asusd 的配置里没找到静止灯的颜色")
	}
	var out string
	for _, s := range m[1:] {
		n, err := strconv.Atoi(s)
		if err != nil || n > 255 {
			return "", fmt.Errorf("asusd 的配置里颜色不对：%s", s)
		}
		out += fmt.Sprintf("%02x", n)
	}
	return out, nil
}

func savedKbdColor() (string, error) {
	b, err := os.ReadFile(kbdConf)
	if err != nil {
		return "", err
	}
	return parseKbdColor(string(b))
}

func asusctl(args ...string) error {
	out, err := exec.Command("asusctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("asusctl %s：%v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func setKbdColor(hex string) error {
	kbdMu.Lock()
	defer kbdMu.Unlock()
	before, _ := os.ReadFile(kbdBright)
	if err := asusctl("aura", "effect", "static", "-c", hex); err != nil {
		return err
	}
	// 换颜色会顺带把亮度拉到 asusd 记着的那档，这里拨回原来的；灯本来关着就开最低一档，不然点了看不见。
	after, _ := os.ReadFile(kbdBright)
	was := strings.TrimSpace(string(before))
	level, ok := map[string]string{"0": "low", "1": "low", "2": "med", "3": "high"}[was]
	if ok && (was == "0" || was != strings.TrimSpace(string(after))) {
		return asusctl("leds", "set", level)
	}
	return nil
}

// reapplyKbd 登录时用：asusd 开机后配置写着静止、灯却可能在闪，照存着的颜色再设一次。
func reapplyKbd() error {
	var err error
	for i := 0; i < 10; i++ { // asusd 可能还没起来
		var hex string
		if hex, err = savedKbdColor(); err == nil {
			if err = setKbdColor(hex); err == nil {
				return nil
			}
		}
		time.Sleep(time.Second)
	}
	return err
}

func handleKbd(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch r.Method {
	case http.MethodGet:
		hex, err := savedKbdColor()
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"color": hex})
	case http.MethodPost:
		// 只认 JSON，别的网站就没法偷偷往这儿发
		if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
			writeErr(w, 415, "只收 JSON")
			return
		}
		var req struct{ Color string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil || !kbdHex.MatchString(req.Color) {
			writeErr(w, 400, "颜色要写成六位小写色码，比如 ffb46b")
			return
		}
		if err := setKbdColor(req.Color); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"color": req.Color})
	default:
		writeErr(w, 405, "只收 GET / POST")
	}
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
