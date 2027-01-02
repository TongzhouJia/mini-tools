// idle_call —— 停手叫我：键盘鼠标停够十分钟，手机就来叫；没反应，每五分钟再叫一回。
//
// 规矩全在 watch.go（不碰真东西，拨钟就能测），这里只管三样：问桌面手停了多久、往手机上发、
// 给手机上「语音剪贴板」的「歇会儿」面板当后台。
package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	poll    = 10 * time.Second
	maxRest = 12 * 60 // 分钟
	tag     = "idle"  // 手机上同一个标签只占一条，后一声顶掉前一声
)

var (
	dataDir  string
	phoneURL string
	idleFrom string

	mu sync.Mutex
	w  = &Watch{Mode: ModeOn}
)

func main() {
	home, _ := os.UserHomeDir()
	port := flag.Int("port", 8101, "端口")
	flag.DurationVar(&w.After, "after", 10*time.Minute, "停手多久叫第一声")
	flag.DurationVar(&w.Every, "every", 5*time.Minute, "没反应，隔多久再叫一声")
	flag.DurationVar(&w.GiveUp, "give-up", time.Hour, "连着叫了这么久还没人理，这一趟就不叫了")
	flag.StringVar(&phoneURL, "phone", "http://192.168.1.92:8093", "手机上「语音剪贴板」听着的地址；写空就只记不发")
	flag.StringVar(&dataDir, "data", filepath.Join(home, ".local", "share", "idle_call"), "数据目录")
	flag.StringVar(&idleFrom, "idle-from", "", "测试用：手停了几秒从这个文件里读，不问桌面")
	flag.Usage = usage
	flag.Parse()

	if err := os.MkdirAll(filepath.Join(dataDir, "记录"), 0o755); err != nil {
		log.Fatalf("建不了数据目录：%v", err)
	}
	load()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", func(rw http.ResponseWriter, r *http.Request) { reply(rw) })
	mux.HandleFunc("POST /api/rest", handleRest)
	mux.HandleFunc("POST /api/pause", act("临时关", func(time.Time) { w.Pause("") }))
	mux.HandleFunc("POST /api/off", act("今天关", func(now time.Time) { w.OffToday(now) }))
	mux.HandleFunc("POST /api/on", act("接着叫", func(now time.Time) { w.Resume(now) }))
	mux.HandleFunc("POST /api/lamp", handleLamp)

	ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", *port))
	if err != nil {
		log.Fatalf("端口 %d 起不来：%v", *port, err)
	}
	log.Printf("停手叫我 已启动 :%d，停手 %v 叫，之后每 %v 再叫", *port, w.After, w.Every)
	go func() { log.Fatal(http.Serve(ln, cors(mux))) }()
	go loop()

	// 整个停掉的时候，手机上那条也收走，不然点它打开是个连不上的面板
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	<-stop
	mu.Lock()
	ringing := w.calls > 0
	mu.Unlock()
	if ringing {
		cancelPhone()
	}
}

// ---------- 一直在转的那圈 ----------

func loop() {
	blind := false
	for ; ; time.Sleep(poll) {
		idle, err := idleTime()
		if err != nil { // 还没登录桌面，或者桌面正重启
			if !blind {
				log.Printf("问不到手停了多久，先不数：%v", err)
			}
			blind = true
			continue
		}
		if blind {
			blind = false
			log.Print("又问得到了，接着数")
		}

		mu.Lock()
		before, now := w.Mode, time.Now()
		call, back := w.Step(now, idle, restLampCalling(now))
		if w.Mode != before {
			save()
		}
		mu.Unlock()

		if back {
			note("回来", idle, 0)
			cancelPhone()
		}
		if call == nil {
			continue
		}
		if err := push(call); err != nil {
			log.Printf("第 %d 声没送到手机：%v", call.N, err)
			note("没送到", idle, call.N)
			mu.Lock()
			w.Missed(now)
			mu.Unlock()
			continue
		}
		log.Printf("叫了第 %d 声：%s", call.N, call.Title)
		note("叫", idle, call.N)
	}
}

var idleRe = regexp.MustCompile(`uint64 (\d+)`)

// idleTime 问 GNOME：键盘、鼠标、触摸板一共停了多久。只有一个时长，按的什么键它不说，这里也不要。
func idleTime() (time.Duration, error) {
	if idleFrom != "" {
		b, err := os.ReadFile(idleFrom)
		if err != nil {
			return 0, err
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(b)))
		return time.Duration(n) * time.Second, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gdbus", "call", "--session",
		"--dest", "org.gnome.Mutter.IdleMonitor",
		"--object-path", "/org/gnome/Mutter/IdleMonitor/Core",
		"--method", "org.gnome.Mutter.IdleMonitor.GetIdletime").Output()
	if err != nil {
		return 0, err
	}
	m := idleRe.FindSubmatch(out)
	if m == nil {
		return 0, fmt.Errorf("看不懂它回的：%s", out)
	}
	ms, err := strconv.ParseInt(string(m[1]), 10, 64)
	return time.Duration(ms) * time.Millisecond, err
}

// restLampCalling：他按大写锁定去歇的头半小时，休息灯自己会在第 10、20、30 分钟往手机上喊，两头别一起喊。
func restLampCalling(now time.Time) bool {
	b, err := os.ReadFile(filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "rest-lamp.state"))
	if err != nil {
		return false
	}
	var s struct {
		State string  `json:"state"`
		Since float64 `json:"since"`
	}
	if json.Unmarshal(b, &s) != nil || s.State != "rest" {
		return false
	}
	return now.Sub(time.Unix(int64(s.Since), 0)) < 31*time.Minute
}

// ---------- 手机 ----------

// 局域网地址不能走梯子，所以 Proxy 留空。
var phone = &http.Client{Timeout: 6 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}

func push(c *Call) error {
	return toPhone(url.Values{
		"title": {c.Title}, "icon": {c.Icon}, "channel": {"idle"}, "tag": {tag}, "open": {"rest"},
	}, c.Body)
}

func cancelPhone() {
	if err := toPhone(url.Values{"cancel": {tag}}, ""); err != nil {
		log.Printf("手机上那条没收掉：%v", err)
	}
}

func toPhone(q url.Values, body string) error {
	if phoneURL == "" {
		return nil
	}
	res, err := phone.Post(phoneURL+"/notify?"+q.Encode(), "text/plain; charset=utf-8", strings.NewReader(body))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	io.Copy(io.Discard, res.Body)
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	return nil
}

// ---------- 手机上那个面板调的接口 ----------

func handleRest(rw http.ResponseWriter, r *http.Request) {
	var q struct {
		Minutes int `json:"minutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.Minutes < 1 || q.Minutes > maxRest {
		fail(rw, 400, fmt.Sprintf("歇多久得是 1 到 %d 分钟", maxRest))
		return
	}
	act(fmt.Sprintf("歇 %d 分钟", q.Minutes), func(now time.Time) { w.StartRest(now, q.Minutes) })(rw, r)
}

// act 换个状态，存下来，把手机上正叫着的那条收掉，回给面板新的样子。
func act(name string, f func(now time.Time)) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		f(time.Now())
		save()
		mu.Unlock()
		log.Printf("手机上点了：%s", name)
		idle, _ := idleTime()
		note(name, idle, 0)
		go cancelPhone()
		reply(rw)
	}
}

// handleLamp 是 voice_clip 关完灯告诉这边的。
func handleLamp(rw http.ResponseWriter, r *http.Request) {
	mu.Lock()
	slept := w.Lamp()
	if slept {
		save()
	}
	mu.Unlock()
	if slept {
		log.Print("灯关了，当他睡了，这一趟不叫")
		idle, _ := idleTime()
		note("关灯", idle, 0)
		go cancelPhone()
	}
	reply(rw)
}

func reply(rw http.ResponseWriter) {
	idle, err := idleTime()
	mu.Lock()
	defer mu.Unlock()
	out := map[string]any{
		"mode": w.Mode, "why": w.Why, "rest": w.Rest, "calls": w.calls, "armed": w.armed,
		"after": int(w.After.Seconds()), "every": int(w.Every.Seconds()), "idle": -1, "until": 0,
	}
	if err == nil {
		out["idle"] = int(idle.Seconds())
	}
	if !w.Until.IsZero() {
		out["until"] = w.Until.Unix()
	}
	rw.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(rw).Encode(out)
}

func fail(rw http.ResponseWriter, code int, msg string) {
	rw.Header().Set("Content-Type", "application/json; charset=utf-8")
	rw.WriteHeader(code)
	json.NewEncoder(rw).Encode(map[string]string{"error": msg})
}

// 手机 App「语音剪贴板」的页面是从 voice_clip（同一台电脑的 :8092）开的，调这边算跨域。
// 只认主机名跟本次请求 Host 一样的 Origin，外面的网站照样调不动。
func cors(h http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Add("Vary", "Origin")
		if o := r.Header.Get("Origin"); o != "" {
			if !sameHost(o, r.Host) {
				fail(rw, 403, "别的网站不许调")
				return
			}
			rw.Header().Set("Access-Control-Allow-Origin", o)
			if r.Method == http.MethodOptions { // POST JSON 会先来这一下预检
				rw.Header().Set("Access-Control-Allow-Methods", "GET, POST")
				rw.Header().Set("Access-Control-Allow-Headers", "Content-Type")
				rw.WriteHeader(http.StatusNoContent)
				return
			}
		}
		h.ServeHTTP(rw, r)
	})
}

func sameHost(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return u.Hostname() == host
}

// ---------- 存 ----------

type saved struct {
	Mode  Mode      `json:"mode"`
	Until time.Time `json:"until"`
	Rest  int       `json:"rest"`
	Why   string    `json:"why"`
}

func statePath() string { return filepath.Join(dataDir, "state.json") }

// save 调用前拿着 mu。歇到一半电脑重启，起来接着算。
func save() {
	b, _ := json.Marshal(saved{w.Mode, w.Until, w.Rest, w.Why})
	tmp := statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		log.Printf("状态没存上：%v", err)
		return
	}
	if err := os.Rename(tmp, statePath()); err != nil {
		log.Printf("状态没存上：%v", err)
	}
}

func load() {
	b, err := os.ReadFile(statePath())
	if err != nil {
		return
	}
	var s saved
	if err := json.Unmarshal(b, &s); err != nil {
		log.Printf("存着的状态读不懂，从头来：%v", err)
		return
	}
	switch s.Mode {
	case ModeRest, ModePause, ModeOff:
		w.Mode, w.Until, w.Rest, w.Why = s.Mode, s.Until, s.Rest, s.Why
	}
}

// note 记一行：过几天看它到底有没有把人叫回来，翻这个。
func note(what string, idle time.Duration, n int) {
	now := time.Now()
	p := filepath.Join(dataDir, "记录", now.Format("2006-01-02")+".csv")
	_, missing := os.Stat(p)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("没记上：%v", err)
		return
	}
	defer f.Close()
	c := csv.NewWriter(f)
	if missing != nil {
		c.Write([]string{"时间", "什么事", "手停了几分钟", "第几声"})
	}
	nth := ""
	if n > 0 {
		nth = strconv.Itoa(n)
	}
	c.Write([]string{now.Format("15:04:05"), what, strconv.Itoa(int(idle.Minutes())), nth})
	c.Flush()
}

func usage() {
	fmt.Fprint(os.Stderr, `idle_call —— 停手叫我

干什么:
  键盘、鼠标、触摸板停够 10 分钟，手机上来一条把他叫回来；没反应，每 5 分钟再叫一回。
  一碰键盘就不叫了，手机上那条自己收掉，下回停手从头数。
  连着叫了一个钟头还没人理，这一趟就不叫了（睡了、出门了）。

在手机上管它（安卓 App「语音剪贴板」顶上的「歇会儿」，点来叫的那条也直接进这里）:
  歇多久      这段不叫，到点照样叫；到点的时候人已经在敲键盘就不叫
  临时关      这一趟不叫；回来碰过键盘，下一趟照叫
  今天关      今天都不叫，明天头一回碰键盘再接着数（凌晨四点换日）
  下拉里的「关灯」也当临时关用：灯关了就是睡了。设了歇多久的不受影响

整个停掉:
  「常用操作」(:8094) 里的「停手叫我」，点一下停、再点一下开。停了开机也不起

怎么调:
  idle_call                 起服务 :8101
  idle_call -after 15m      停手 15 分钟才叫
  idle_call -every 3m       每 3 分钟再叫
  idle_call -phone ""       只记不发
  接口：GET /api/state，POST /api/rest {"minutes":30}，POST /api/pause、/api/off、/api/on、/api/lamp

产物落哪:
  ~/.local/share/idle_call/记录/日期.csv   几点叫的、几点回来的，一件事一行
  ~/.local/share/idle_call/state.json      歇到几点、关没关，重启接着算

依赖什么:
  GNOME（gdbus 问它手停了多久；只拿到一个时长，按了什么键它不说）
  手机上的「语音剪贴板」App，连着家里 WiFi

有哪些坑:
  - 电脑合盖睡了就叫不了
  - 手机不在家里 WiFi 上发不到，一分钟试一回
  - 看视频、看纸不碰键盘鼠标，也算停手，先点「歇会儿」
  - 大写锁定那颗休息灯正在喊的半小时里，这边不出声

`)
	flag.PrintDefaults()
}
