// tangxue：手机 App「躺着学」的电脑端。给 App 供题、存答案、判题。
// 页面在 App 自己的 assets 里（~/android/tangxue），这里只管数据：题原样发过去，App 自己解析。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const help = `tangxue —— 手机 App「躺着学」的电脑端（默认 :8096，局域网能连）

干什么：
  手机上一句一句做翻译题：上面是中文，下面自己写日语（或英语），
  判不判自己选，「语法」按钮看讲解。这个服务给 App 供题、存答案、判题。
  页面在 App 里头，电脑关着也能接着做上回存下的题，只是不能判、答案先攒在手机上。

题从哪来：
  -dir 目录（默认 ~/Documents/我太想进步了🥺/躺着学）里的 .md / .csv / .txt，连子目录；
  . 或 _ 开头的文件和目录不算。格式见那个目录里的 _格式说明.md。
  往里放文件就行，App 列表上点「刷新」就有了。
语法从哪来（App 那边拼）：
  题组自己写的讲解 → 文件开头或「## 语法」那段 → 按题组标题里的点号（「② 26＋31：…」）
  去 -grammar 目录（默认 ~/Documents/我太想进步了🥺/日语）的各站讲解 NN_第X站_*.md 里找。
答案存哪：
  -data 目录（默认 ~/.local/share/tangxue）的 answers.jsonl，交一句一行；
  判过的另有一行 "type":"judge"，用 id 对上。
判题：
  外调本机的 claude 命令行（claude -p），用你自己的 Claude 账号，不另花钱、算正常额度。
  命令行没登录就判不了（App 里会说），登录一次：在终端跑  claude auth login
  -model 模型（默认 opus）、-effort 思考档（默认 low）、-proxy 代理（默认 http://127.0.0.1:7897，
  进程自己带了 HTTPS_PROXY 就用它的）。
  判题的口气：-data 目录里的 口气.txt，有就整段换掉默认口气，现改现生效、不用重启。

用法：
  tangxue               起服务（平时归 systemd 用户单元 tangxue.service 管，开机自起）
  tangxue -judge-test   在终端判一句样题，看通不通、要几秒
  tangxue -page FILE    / 上给的网页（默认 ~/android/tangxue/assets/index.html，跟 App 里那份同一个文件，
                        电脑浏览器或手机浏览器开 http://<电脑>:8096/ 也能做题）
`

var (
	port      = flag.Int("port", 8096, "端口")
	setsDir   = flag.String("dir", "~/Documents/我太想进步了🥺/躺着学", "题目文件目录")
	gramDir   = flag.String("grammar", "~/Documents/我太想进步了🥺/日语", "各站讲解所在目录")
	dataDir   = flag.String("data", "~/.local/share/tangxue", "答案、判题工作目录")
	model     = flag.String("model", "opus", "判题用的模型（claude --model）")
	effort    = flag.String("effort", "low", "判题的思考档（low/medium/high，空＝默认）")
	proxy     = flag.String("proxy", "http://127.0.0.1:7897", "claude 联网走的代理（进程环境里已有 HTTPS_PROXY 就不管这个）")
	pagePath  = flag.String("page", "~/android/tangxue/assets/index.html", "/ 上给的网页")
	judgeTest = flag.Bool("judge-test", false, "判一句样题就退出")
)

func expand(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

type server struct {
	sets, gram, data, page string
	claude                 string
	env                    []string
	mu                     sync.Mutex // answers.jsonl
}

func main() {
	flag.Usage = func() { fmt.Fprint(os.Stderr, help, "\n开关：\n"); flag.PrintDefaults() }
	for _, a := range os.Args[1:] {
		if a == "help" {
			flag.Usage()
			return
		}
	}
	flag.Parse()

	s := &server{sets: expand(*setsDir), gram: expand(*gramDir), data: expand(*dataDir), page: expand(*pagePath)}
	if err := os.MkdirAll(filepath.Join(s.data, "judge"), 0o755); err != nil {
		log.Fatalf("建不了数据目录：%v", err)
	}
	s.claude = findClaude()
	s.env = append(os.Environ(), "DISABLE_AUTOUPDATER=1")
	if os.Getenv("HTTPS_PROXY") == "" && os.Getenv("https_proxy") == "" && *proxy != "" {
		s.env = append(s.env, "HTTPS_PROXY="+*proxy, "HTTP_PROXY="+*proxy, "NO_PROXY=localhost,127.0.0.1,::1")
	}

	if *judgeTest {
		q := judgeReq{
			Title: "③ 35＋36：挂在た形后面（做过／最好）",
			Zh:    "最好别拔这根线缆。", Hint: "この、ケーブル、抜きます（ぬきます）",
			Ref: "このケーブルを抜（ぬ）かないほうがいいです。", Note: "「最好别」前面用 ない形",
			Mine: "このケーブルを抜いたほうがいいです",
		}
		t := time.Now()
		r, err := s.runJudge(context.Background(), q)
		if err != nil {
			fmt.Println("没判成：", err)
			os.Exit(1)
		}
		b, _ := json.MarshalIndent(r, "", "  ")
		fmt.Printf("%s\n用时 %.1f 秒（模型 %s，档 %s）\n", b, time.Since(t).Seconds(), *model, *effort)
		return
	}

	if _, err := os.Stat(s.sets); err != nil {
		log.Printf("题目目录不在：%s（App 会显示空列表）", s.sets)
	}
	if s.claude == "" {
		log.Printf("找不到 claude 命令行，判题会失败")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/sets", s.handleSets)
	mux.HandleFunc("/api/answer", s.handleAnswer)
	mux.HandleFunc("/api/judge", s.handleJudge)
	mux.HandleFunc("/api/ping", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]any{"ok": true}) })
	mux.HandleFunc("/", s.handlePage)
	addr := fmt.Sprintf("0.0.0.0:%d", *port)
	log.Printf("躺着学 在 %s，题目 %s，答案 %s", addr, s.sets, filepath.Join(s.data, "answers.jsonl"))
	log.Fatal(http.ListenAndServe(addr, logged(mux)))
}

func findClaude() string {
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	p := expand("~/.local/bin/claude")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// ---------- 题和语法 ----------

type fileOut struct {
	File  string `json:"file"`
	Mtime int64  `json:"mtime"`
	Text  string `json:"text"`
}

func readFiles(root string, keep func(rel, name string) bool) []fileOut {
	out := []fileOut{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if p != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if !keep(rel, name) {
			return nil
		}
		info, err := os.Stat(p)
		if err != nil || info.Size() > 2<<20 {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		out = append(out, fileOut{rel, info.ModTime().UnixMilli(), string(b)})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Mtime > out[j].Mtime })
	return out
}

// 各站讲解：NN_第X站_*.md，只要最上面一层，动词表那种不是讲解。
var stationRe = regexp.MustCompile(`^\d\d_第.+站_.+\.md$`)

func (s *server) handleSets(w http.ResponseWriter, r *http.Request) {
	sets := readFiles(s.sets, func(rel, name string) bool {
		switch strings.ToLower(filepath.Ext(name)) {
		case ".md", ".csv", ".txt":
			return true
		}
		return false
	})
	gram := readFiles(s.gram, func(rel, name string) bool {
		return rel == name && stationRe.MatchString(name) && !strings.Contains(name, "动词表")
	})
	writeJSON(w, map[string]any{"sets": sets, "grammar": gram, "judge": s.claude != ""})
}

// ---------- 答案 ----------

func (s *server) handleAnswer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var m map[string]any
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&m); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	m["saved"] = time.Now().Format(time.RFC3339)
	if err := s.appendLine(m); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *server) appendLine(m map[string]any) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(filepath.Join(s.data, "answers.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// ---------- 判题 ----------

type judgeReq struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Zh    string `json:"zh"`
	Hint  string `json:"hint"`
	Ref   string `json:"ref"`
	Note  string `json:"note"`
	Mine  string `json:"mine"`
}

type judgeResp struct {
	OK    bool   `json:"ok"`
	Fixed string `json:"fixed"`
	Say   string `json:"say"`
}

const judgeRules = `你在陪一个中国男生学外语（多半是日语，有时英语）。每次给你一道翻译题：原句（多半是中文）、给他的词、参考答案、他写的。你只判这一句。

【怎么算对】
- 意思对、语法对、对方听得懂，就算对。参考答案只是一种说法，别的自然说法也算对。
- 这些不算错，顶多顺嘴提一句：标点、空格、全角半角；片假名拼错（他是从输入法候选里挑的）；读音对、汉字挑成了同音的别的字（他用语音输入，字是输入法猜的）；可有可无的 は 没写；两个宾语前后换了位置；参考答案里括号标的读音、括号里可省的部分。
- 这些算错：助词用错或漏了、变形错、时态错、肯定否定反了、自动词他动词选反、用错词让意思变了、原句里有的意思漏了。
- 空着、只写一半、写成了中文：算错。

【输出】只输出 JSON，三个字段：
- ok：对就 true，错就 false。
- fixed：错的时候写出对的整句——在他写的上面改，他的说法能留就留，改了的地方用 **加粗**；对的时候给空字符串。
- say：跟他说的话，两三句，短：
  - 错了：先一句说错在哪（缺什么、哪个换成哪个），再一句说为什么——用正经语法名目（主语、直接宾语、间接宾语、自动词、他动词、て形、ない形、た形……），底子是「这个动词带几个坑、坑上贴什么助词」，地点和时间不算宾语。只拿他这一句讲，不造新例句，他写对的地方不用讲。
  - 对了：夸他；他的说法跟参考答案不一样但也对，就告诉他这样也对。`

// 口气单放：-data 目录里有 口气.txt 就整段用它（每次判题现读，改了不用重启），没有用这句。
const defaultTone = `【口气】亲切、带劲，像坐在旁边陪他学的人。对了跟着他高兴，错了说语法、不说他。可以用人脸、动物脸表情，换着用；不用星星、对勾这类符号。`

func (s *server) systemPrompt() string {
	tone := defaultTone
	if b, err := os.ReadFile(filepath.Join(s.data, "口气.txt")); err == nil && strings.TrimSpace(string(b)) != "" {
		tone = strings.TrimSpace(string(b))
	}
	return judgeRules + "\n\n" + tone
}

const judgeSchema = `{"type":"object","properties":{"ok":{"type":"boolean"},"fixed":{"type":"string"},"say":{"type":"string"}},"required":["ok","fixed","say"],"additionalProperties":false}`

var errNotLoggedIn = errors.New("电脑上的 Claude 命令行还没登录，判不了。在电脑终端跑一次：claude auth login")

func orDefault(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}

func (s *server) runJudge(ctx context.Context, q judgeReq) (judgeResp, error) {
	if s.claude == "" {
		return judgeResp{}, errors.New("电脑上找不到 claude 命令行")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "这组练的：%s\n", orDefault(q.Title, "（没写）"))
	fmt.Fprintf(&b, "原句：%s\n", q.Zh)
	fmt.Fprintf(&b, "给他的词：%s\n", orDefault(q.Hint, "（没给）"))
	fmt.Fprintf(&b, "参考答案：%s\n", orDefault(q.Ref, "（没有）"))
	if strings.TrimSpace(q.Note) != "" {
		fmt.Fprintf(&b, "参考答案的注：%s\n", q.Note)
	}
	fmt.Fprintf(&b, "他写的：%s\n", orDefault(q.Mine, "（空着）"))

	args := []string{"-p", b.String(),
		"--model", *model,
		"--system-prompt", s.systemPrompt(),
		"--tools", "",
		"--no-session-persistence",
		"--strict-mcp-config",
		"--setting-sources", "",
		"--output-format", "json",
		"--json-schema", judgeSchema,
	}
	if *effort != "" {
		args = append(args, "--effort", *effort)
	}
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.claude, args...)
	cmd.Dir = filepath.Join(s.data, "judge") // 空目录：没有 CLAUDE.md、没有记忆
	cmd.Env = s.env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	all := out.String() + errb.String()
	if strings.Contains(all, "Not logged in") || strings.Contains(all, "/login") {
		return judgeResp{}, errNotLoggedIn
	}
	if ctx.Err() == context.DeadlineExceeded {
		return judgeResp{}, errors.New("判了 150 秒还没出来，算了")
	}
	var res struct {
		IsError    bool            `json:"is_error"`
		Result     string          `json:"result"`
		Structured json.RawMessage `json:"structured_output"`
	}
	if jerr := json.Unmarshal(out.Bytes(), &res); jerr != nil {
		if err != nil {
			return judgeResp{}, fmt.Errorf("claude 出错：%v %s", err, tail(errb.String(), 300))
		}
		return judgeResp{}, fmt.Errorf("claude 回的看不懂：%s", tail(out.String(), 300))
	}
	var jr judgeResp
	if len(res.Structured) > 0 && string(res.Structured) != "null" && json.Unmarshal(res.Structured, &jr) == nil {
		return jr, nil
	}
	if i, j := strings.Index(res.Result, "{"), strings.LastIndex(res.Result, "}"); i >= 0 && j > i {
		if json.Unmarshal([]byte(res.Result[i:j+1]), &jr) == nil {
			return jr, nil
		}
	}
	return judgeResp{}, fmt.Errorf("claude 没给判题结果：%s", tail(res.Result, 300))
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > n {
		return "…" + string(r[len(r)-n:])
	}
	return s
}

func (s *server) handleJudge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var q judgeReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&q); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	t := time.Now()
	res, err := s.runJudge(r.Context(), q)
	secs := time.Since(t).Seconds()
	if err != nil {
		log.Printf("判题失败（%.1f 秒）：%v", secs, err)
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}
	log.Printf("判完 %.1f 秒：ok=%v", secs, res.OK)
	s.appendLine(map[string]any{"type": "judge", "id": q.ID, "ok": res.OK, "fixed": res.Fixed, "say": res.Say,
		"secs": float64(int(secs*10)) / 10, "saved": time.Now().Format(time.RFC3339)})
	writeJSON(w, map[string]any{"ok": res.OK, "fixed": res.Fixed, "say": res.Say, "secs": secs})
}

// ---------- 页面、杂项 ----------

func (s *server) handlePage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	b, err := os.ReadFile(s.page)
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "躺着学的电脑端在跑。页面在手机 App 里。")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) { w.code = c; w.ResponseWriter.WriteHeader(c) }

func logged(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{w, 200}
		h.ServeHTTP(sw, r)
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/ping" {
			log.Printf("%s %s %d %s", r.Method, r.URL.Path, sw.code, r.RemoteAddr)
		}
	})
}
