// agy_chat: 手机浏览器跟电脑里的 Antigravity（agy 命令行）聊天。手机到电脑走家里局域网，不开 Antigravity 的远程控制。
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const help = `agy_chat —— 手机上跟电脑里的 Antigravity 聊天（默认 :8097，只让 Pixel 连）

干什么：
  手机浏览器打开 http://192.168.1.91:8097/ ，像聊天软件一样发消息。电脑这边每条消息调一次
  agy（Antigravity 的命令行），接着同一个对话往下聊，回复显示回手机上。右上角「新对话」从头开一个。
  手机锁屏、切走都没关系：消息交给电脑就在电脑上等回复，回来打开页面就看得到。

走哪儿、存哪儿：
  手机 → 电脑：家里局域网直连，不经过任何服务器；所以出门在外用不了。
  电脑 → 模型：agy 照常把消息发给谷歌（模型在谷歌那边跑，Antigravity 桌面版也一样，这步躲不掉）。
  不碰 Antigravity 的「远程控制」：那个会把会话挂到 antigravity.google.com，同一个谷歌号登录的设备都能打开看、接着发。
  对话记录只在这台电脑上：agy 自己存在 ~/.gemini/antigravity-cli/conversations/（一个对话一个 .db），
  这个服务另存一份在 -data 目录的 state.json（页面刷新后要显示前面聊过的）；点「新对话」时旧的挪进 -data/old/。
  服务日志只记状态码和用时，不记聊天内容。

谁能连：
  -allow 列的 IP（默认 192.168.1.92，Pixel）加本机。别的设备打开只看到「不让连」。搬家换了网、IP 变了就改这个。

怎么调 agy：
  在 -data/ws 这个空目录里跑：agy --print=消息 [--conversation 上一轮的对话ID] --output-format json --sandbox
  --sandbox 限制它跑命令（他的 agy 设置是工具一律自动批准）；只在这个空目录里跑，agy 是按目录分对话的，别的目录看不到这些。
  模型用 agy 自己设置里选的（~/.gemini/antigravity-cli/settings.json 的 model），-model 可以单独指定（agy models 列全部）。
  一条回复一般十几秒到半分钟，其中十秒左右是 agy 启动；-timeout 管最长等多久。
  agy 没登录或登录过期会报 authentication required：电脑终端里跑一次 agy，选谷歌登录。

用法：
  agy_chat                起服务（平时归 systemd 用户单元 agy_chat.service 管，开机自起）
  agy_chat -port 8097 -allow 192.168.1.92,192.168.1.93 -data ~/.local/share/agy_chat -model gemini-4-carbon-low -timeout 3m
`

//go:embed index.html
var indexHTML []byte

type msg struct {
	Role string `json:"role"` // me 手机上发的 / ai 回复 / err 出错
	Text string `json:"text"`
	At   int64  `json:"at"`
}

type state struct {
	Conv string `json:"conversation_id"`
	Msgs []msg  `json:"messages"`
}

type server struct {
	agy, ws, data, model string
	timeout              time.Duration
	allow                map[string]bool

	mu        sync.Mutex
	st        state
	busy      bool
	busySince time.Time
}

func main() {
	flag.Usage = func() { fmt.Fprint(os.Stderr, help, "\n参数：\n"); flag.PrintDefaults() }
	home, _ := os.UserHomeDir()
	port := flag.Int("port", 8097, "监听端口（0.0.0.0，靠 -allow 挡人）")
	allow := flag.String("allow", "192.168.1.92", "允许连的 IP，逗号隔开（本机总是允许）")
	data := flag.String("data", filepath.Join(home, ".local/share/agy_chat"), "数据目录：state.json、old/、ws/")
	model := flag.String("model", "", "模型 ID，空＝用 agy 设置里的")
	timeout := flag.Duration("timeout", 3*time.Minute, "一条回复最长等多久")
	agyPath := flag.String("agy", filepath.Join(home, ".local/bin/agy"), "agy 命令行在哪")
	flag.Parse()

	if _, err := os.Stat(*agyPath); err != nil {
		log.Fatalf("找不到 agy（%s）：先装 Antigravity 命令行：curl -fsSL https://antigravity.google/cli/install.sh | bash", *agyPath)
	}
	s := &server{agy: *agyPath, data: *data, ws: filepath.Join(*data, "ws"), model: *model, timeout: *timeout, allow: map[string]bool{}}
	for _, ip := range strings.Split(*allow, ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			s.allow[ip] = true
		}
	}
	for _, d := range []string{s.data, s.ws, filepath.Join(s.data, "old")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			log.Fatal(err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.data, "state.json")); err == nil {
		if err := json.Unmarshal(b, &s.st); err != nil {
			log.Printf("state.json 读不懂，当成空的：%v", err)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(indexHTML)
	})
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("POST /api/send", s.handleSend)
	mux.HandleFunc("POST /api/new", s.handleNew)

	addr := fmt.Sprintf("0.0.0.0:%d", *port)
	log.Printf("agy_chat 在 %s，允许 %s 和本机", addr, *allow)
	log.Fatal(http.ListenAndServe(addr, s.guard(mux)))
}

// isOwnAddr：在这台电脑上用它自己的局域网地址（192.168.x.x）打开时，来源 IP 就是本机网卡的地址，也算本机
func isOwnAddr(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// 只放本机和 -allow 里的 IP；日志只记路径、状态码、用时，不记内容
func (s *server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if ip == nil || !(ip.IsLoopback() || s.allow[ip.String()] || isOwnAddr(ip)) {
			log.Printf("挡掉 %s %s", host, r.URL.Path)
			http.Error(w, "这台设备不让连（agy_chat -allow 里没有它的 IP）", http.StatusForbidden)
			return
		}
		start := time.Now()
		rec := &statusRec{ResponseWriter: w, code: 200}
		next.ServeHTTP(rec, r)
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/state" {
			log.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.code, time.Since(start).Round(time.Millisecond))
		}
	})
}

type statusRec struct {
	http.ResponseWriter
	code int
}

func (r *statusRec) WriteHeader(c int) { r.code = c; r.ResponseWriter.WriteHeader(c) }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *server) handleState(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{"conversation_id": s.st.Conv, "messages": s.st.Msgs, "busy": s.busy}
	if s.busy {
		out["busy_seconds"] = int(time.Since(s.busySince).Seconds())
	}
	writeJSON(w, 200, out)
}

// 收下就回，agy 在后台跑；页面靠轮询 /api/state 拿回复，手机锁屏、断开都不耽误
func (s *server) handleSend(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		writeJSON(w, 400, map[string]string{"error": "请求看不懂"})
		return
	}
	text := strings.TrimSpace(in.Text)
	if text == "" {
		writeJSON(w, 400, map[string]string{"error": "空的"})
		return
	}
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "上一条还在等回复"})
		return
	}
	s.busy, s.busySince = true, time.Now()
	s.st.Msgs = append(s.st.Msgs, msg{Role: "me", Text: text, At: time.Now().Unix()})
	conv := s.st.Conv
	s.saveLocked()
	s.mu.Unlock()

	go func() {
		reply, newConv, err := s.ask(text, conv)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.busy = false
		if newConv != "" && s.st.Conv == conv { // 中途点了「新对话」就别把旧对话的 ID 写回去
			s.st.Conv = newConv
		}
		if err != nil {
			s.st.Msgs = append(s.st.Msgs, msg{Role: "err", Text: err.Error(), At: time.Now().Unix()})
		} else {
			s.st.Msgs = append(s.st.Msgs, msg{Role: "ai", Text: reply, At: time.Now().Unix()})
		}
		s.saveLocked()
	}()
	writeJSON(w, 202, map[string]bool{"ok": true})
}

func (s *server) handleNew(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy {
		writeJSON(w, 409, map[string]string{"error": "还在等回复，等这条回完再开新的"})
		return
	}
	if len(s.st.Msgs) > 0 {
		name := time.Now().Format("20060102-150405")
		if s.st.Conv != "" {
			name += "-" + s.st.Conv[:min(8, len(s.st.Conv))]
		}
		if b, err := json.MarshalIndent(s.st, "", " "); err == nil {
			os.WriteFile(filepath.Join(s.data, "old", name+".json"), b, 0o600)
		}
	}
	s.st = state{}
	s.saveLocked()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *server) saveLocked() {
	b, err := json.MarshalIndent(s.st, "", " ")
	if err != nil {
		log.Printf("存 state.json 失败：%v", err)
		return
	}
	tmp := filepath.Join(s.data, "state.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		err = os.Rename(tmp, filepath.Join(s.data, "state.json"))
		if err != nil {
			log.Printf("存 state.json 失败：%v", err)
		}
	}
}

// 调一次 agy：返回回复、对话 ID（第一轮由 agy 新建）
func (s *server) ask(text, conv string) (string, string, error) {
	args := []string{"--print=" + text, "--output-format", "json", "--sandbox",
		"--print-timeout", s.timeout.String()}
	if conv != "" {
		args = append(args, "--conversation", conv)
	}
	if s.model != "" {
		args = append(args, "--model", s.model)
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout+30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.agy, args...)
	cmd.Dir = s.ws // Stdin 留空＝/dev/null，不然它会等终端输入
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	runErr := cmd.Run()
	log.Printf("agy 用了 %s（退出码 %d）", time.Since(start).Round(100*time.Millisecond), cmd.ProcessState.ExitCode())

	var res struct {
		Conv     string `json:"conversation_id"`
		Status   string `json:"status"`
		Response string `json:"response"`
		Error    any    `json:"error"`
		Finished string `json:"finished_reason"`
	}
	for _, line := range strings.Split(stdout.String(), "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &res) == nil {
			break
		}
	}
	if res.Status == "SUCCESS" && strings.TrimSpace(res.Response) != "" {
		return strings.TrimSpace(res.Response), res.Conv, nil
	}
	// 走到这儿都算没回成：把能看懂的原因拼出来
	why := ""
	switch {
	case ctx.Err() != nil:
		why = "等太久了，没回"
	case res.Status != "":
		why = "agy 说 " + res.Status
		if res.Finished != "" {
			why += "（" + res.Finished + "）"
		}
		if res.Error != nil {
			b, _ := json.Marshal(res.Error)
			why += "：" + string(b)
		}
	case runErr != nil:
		why = "agy 出错：" + runErr.Error()
	default:
		why = "agy 没给回复"
	}
	if tail := lastLines(stderr.String(), 3); tail != "" {
		why += "\n" + tail
	}
	if strings.Contains(stderr.String()+stdout.String(), "authentication required") {
		why = "agy 没登录：电脑终端里跑一次 agy，选谷歌登录\n" + why
	}
	return "", res.Conv, errors.New(why)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.Join(lines, "\n")
	if len([]rune(out)) > 400 {
		out = string([]rune(out)[:400]) + "…"
	}
	return out
}
