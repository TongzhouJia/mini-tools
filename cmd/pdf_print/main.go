// pdf_print：批量打印 PDF——网页上打开一个文件夹，每个 PDF 每页一张小图，点选要打的页，
// 选好一次打印（拼成一个 PDF 送打印机）。2026-12-16 他要的：「一个文件里只有一页要打，但连着好多文件，想一块打」。
package main

import (
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

//go:embed index.html
var indexHTML []byte

const help = `pdf_print —— 批量打印 PDF（默认 :8099，只监听本机）

干什么：
  网页上打开一个文件夹，列出里面的 PDF（按文件名自然排序：2 排在 10 前面），每页一张小图。
  点小图选页，再点一下取消；Shift＋点＝把上回点的那张到这张中间的全选上（跨文件也行）。
  选好点「打印」：选中的页按页面上的先后（文件顺序、页码顺序）拼成一个 PDF，一次送打印机。
  适合「好多个 PDF，每个只打其中一两页」。
  文件夹：地址栏里粘路径（文件管理器里 Ctrl+Alt+C 复制的就行，粘文件路径也行、会打开它所在的文件夹），
  或者点下面的子文件夹、「上一层」。下回打开记着上回的文件夹。

开关：
  -port     端口（默认 8099）
  -printer  打印机队列名（默认 Lenovo_L100W_AF_8F_1C）
  -dir      第一次打开的文件夹（默认 ~/Downloads）

产物：
  拼好的 PDF：~/.cache/pdf_print/打印/<时间>.pdf（留最近 20 份，打印机没开时可以拿它自己打）
  小图缓存：~/.cache/pdf_print/小图/
  上回开的文件夹：~/.local/state/pdf_print/last-dir

依赖：pdfinfo、pdftoppm、pdfseparate、pdfunite（poppler-utils）、lp。
防别的网站借浏览器乱打印：只认 127.0.0.1/localhost 这个端口，打印要 POST 加 X-Pdf-Print 头。
`

var (
	port    = flag.Int("port", 8099, "端口")
	printer = flag.String("printer", "Lenovo_L100W_AF_8F_1C", "打印机队列名")
	defDir  = flag.String("dir", "~/Downloads", "第一次打开的文件夹")

	cacheDir, stateFile string
	renderSem           = make(chan struct{}, 4) // 同时最多 4 个 pdftoppm
)

func expand(p string) string {
	p = strings.TrimSpace(strings.Trim(strings.TrimSpace(p), `'"`))
	p = strings.TrimPrefix(p, "file://")
	if p == "~" || strings.HasPrefix(p, "~/") {
		h, _ := os.UserHomeDir()
		p = filepath.Join(h, strings.TrimPrefix(p, "~"))
	}
	return filepath.Clean(p)
}

func main() {
	flag.Usage = func() { fmt.Fprint(os.Stderr, help) }
	flag.Parse()
	h, _ := os.UserHomeDir()
	cacheDir = filepath.Join(h, ".cache", "pdf_print")
	stateFile = filepath.Join(h, ".local", "state", "pdf_print", "last-dir")
	for _, d := range []string{filepath.Join(cacheDir, "小图"), filepath.Join(cacheDir, "打印"), filepath.Dir(stateFile)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			log.Fatal(err)
		}
	}
	for _, b := range []string{"pdfinfo", "pdftoppm", "pdfseparate", "pdfunite", "lp"} {
		if _, err := exec.LookPath(b); err != nil {
			log.Printf("找不到 %s（%v）", b, err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(indexHTML)
	})
	mux.HandleFunc("GET /api/list", apiList)
	mux.HandleFunc("GET /api/thumb", apiThumb)
	mux.HandleFunc("POST /api/print", apiPrint)
	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	log.Printf("批量打印：http://%s/", addr)
	log.Fatal(http.ListenAndServe(addr, guard(mux)))
}

// guard：只认本机这个端口的 Host（防 DNS 重绑定）；打印要带 X-Pdf-Print 头、同源（防别的网页借浏览器点）。
func guard(h http.Handler) http.Handler {
	ok := map[string]bool{fmt.Sprintf("127.0.0.1:%d", *port): true, fmt.Sprintf("localhost:%d", *port): true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok[r.Host] {
			http.Error(w, "只认 127.0.0.1 / localhost", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			o := strings.TrimPrefix(strings.TrimPrefix(r.Header.Get("Origin"), "http://"), "https://")
			if r.Header.Get("X-Pdf-Print") != "1" || (o != "" && !ok[o]) {
				http.Error(w, "不认这个来源", http.StatusForbidden)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}

// ---------- 列文件夹 ----------

// natLess：文件名自然排序，数字按大小比（第2课 在 第10课 前面）。
func natLess(a, b string) bool {
	ra, rb := []rune(strings.ToLower(a)), []rune(strings.ToLower(b))
	i, j := 0, 0
	for i < len(ra) && j < len(rb) {
		if unicode.IsDigit(ra[i]) && unicode.IsDigit(rb[j]) {
			si, sj := i, j
			for i < len(ra) && unicode.IsDigit(ra[i]) {
				i++
			}
			for j < len(rb) && unicode.IsDigit(rb[j]) {
				j++
			}
			na := strings.TrimLeft(string(ra[si:i]), "0")
			nb := strings.TrimLeft(string(rb[sj:j]), "0")
			if len(na) != len(nb) {
				return len(na) < len(nb)
			}
			if na != nb {
				return na < nb
			}
			continue
		}
		if ra[i] != rb[j] {
			return ra[i] < rb[j]
		}
		i++
		j++
	}
	return len(ra)-i < len(rb)-j
}

var pagesRe = regexp.MustCompile(`(?m)^Pages:\s+(\d+)`)

func pageCount(f string) (int, error) {
	out, err := exec.Command("pdfinfo", f).CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("pdfinfo 读不了：%s", lastLine(string(out)))
	}
	m := pagesRe.FindSubmatch(out)
	if m == nil {
		return 0, errors.New("看不出几页")
	}
	n, _ := strconv.Atoi(string(m[1]))
	return n, nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

type pdfFile struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Pages int    `json:"pages"`
	Err   string `json:"err,omitempty"`
}

func isPDF(name string) bool { return strings.EqualFold(filepath.Ext(name), ".pdf") }

func apiList(w http.ResponseWriter, r *http.Request) {
	dir := r.URL.Query().Get("dir")
	if strings.TrimSpace(dir) == "" {
		if b, err := os.ReadFile(stateFile); err == nil {
			dir = string(b)
		} else {
			dir = *defDir
		}
	}
	dir = expand(dir)
	if fi, err := os.Stat(dir); err == nil && !fi.IsDir() {
		dir = filepath.Dir(dir) // 粘的是文件路径：开它所在的文件夹
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		http.Error(w, "打不开这个文件夹："+err.Error(), http.StatusBadRequest)
		return
	}
	os.WriteFile(stateFile, []byte(dir), 0o644)
	dirs := []string{}
	files := []pdfFile{}
	for _, e := range ents {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(dir, name)
		fi, err := os.Stat(full) // 跟着软链接走
		if err != nil {
			continue
		}
		if fi.IsDir() {
			dirs = append(dirs, name)
		} else if fi.Mode().IsRegular() && isPDF(name) {
			files = append(files, pdfFile{Name: name, Path: full})
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return natLess(dirs[i], dirs[j]) })
	sort.Slice(files, func(i, j int) bool { return natLess(files[i].Name, files[j].Name) })
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i := range files {
		wg.Add(1)
		sem <- struct{}{}
		go func(f *pdfFile) {
			defer func() { <-sem; wg.Done() }()
			n, err := pageCount(f.Path)
			f.Pages = n
			if err != nil {
				f.Err = err.Error()
			}
		}(&files[i])
	}
	wg.Wait()
	parent := filepath.Dir(dir)
	if parent == dir {
		parent = ""
	}
	writeJSON(w, map[string]any{"dir": dir, "parent": parent, "dirs": dirs, "files": files})
}

// ---------- 小图 ----------

// checkPDF：只认存在的普通 .pdf 文件（绝对路径）。
func checkPDF(f string) (os.FileInfo, error) {
	if !filepath.IsAbs(f) || !isPDF(f) {
		return nil, errors.New("不是 PDF")
	}
	fi, err := os.Stat(f)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("不是普通文件")
	}
	return fi, nil
}

func apiThumb(w http.ResponseWriter, r *http.Request) {
	f := r.URL.Query().Get("f")
	p, _ := strconv.Atoi(r.URL.Query().Get("p"))
	fi, err := checkPDF(f)
	if err != nil || p < 1 {
		http.NotFound(w, r)
		return
	}
	sum := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d|%d", f, fi.Size(), fi.ModTime().UnixNano(), p)))
	png := filepath.Join(cacheDir, "小图", hex.EncodeToString(sum[:])+".png")
	if _, err := os.Stat(png); err != nil {
		renderSem <- struct{}{}
		prefix := strings.TrimSuffix(png, ".png")
		out, err := exec.Command("pdftoppm", "-f", strconv.Itoa(p), "-l", strconv.Itoa(p), "-png",
			"-scale-to", "320", "-singlefile", f, prefix).CombinedOutput()
		<-renderSem
		if err != nil {
			http.Error(w, "这页画不出来："+lastLine(string(out)), http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Cache-Control", "max-age=86400")
	http.ServeFile(w, r, png)
}

// ---------- 打印 ----------

type pick struct {
	F string `json:"f"`
	P int    `json:"p"`
}

var lpIDRe = regexp.MustCompile(`request id is (\S+)`)

var printMu sync.Mutex // 一次只拼一份，免得两下连点打两遍还撞文件名

func apiPrint(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pages []pick `json:"pages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Pages) == 0 {
		http.Error(w, "没选页", http.StatusBadRequest)
		return
	}
	if len(req.Pages) > 500 {
		http.Error(w, "一次最多 500 页", http.StatusBadRequest)
		return
	}
	for _, x := range req.Pages {
		if _, err := checkPDF(x.F); err != nil || x.P < 1 {
			http.Error(w, fmt.Sprintf("「%s」第 %d 页不对：%v", filepath.Base(x.F), x.P, err), http.StatusBadRequest)
			return
		}
	}
	printMu.Lock()
	defer printMu.Unlock()

	tmp, err := os.MkdirTemp(cacheDir, "拼-")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer os.RemoveAll(tmp)
	parts := make([]string, 0, len(req.Pages))
	for i, x := range req.Pages {
		one := filepath.Join(tmp, fmt.Sprintf("%04d.pdf", i))
		out, err := exec.Command("pdfseparate", "-f", strconv.Itoa(x.P), "-l", strconv.Itoa(x.P), x.F, one).CombinedOutput()
		if err != nil {
			http.Error(w, fmt.Sprintf("「%s」第 %d 页拆不出来：%s", filepath.Base(x.F), x.P, lastLine(string(out))), http.StatusInternalServerError)
			return
		}
		parts = append(parts, one)
	}
	merged := filepath.Join(cacheDir, "打印", time.Now().Format("20060102-150405")+".pdf")
	out, err := exec.Command("pdfunite", append(parts, merged)...).CombinedOutput()
	if err != nil {
		http.Error(w, "拼不成一个 PDF："+lastLine(string(out)), http.StatusInternalServerError)
		return
	}
	trimOld(filepath.Join(cacheDir, "打印"), 20)

	out, err = exec.Command("lp", "-d", *printer, "-o", "fit-to-page", merged).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "does not exist") || strings.Contains(msg, "not exist") {
			msg = "打印机好像没开（队列不在）"
		}
		http.Error(w, fmt.Sprintf("没送出去：%s。拼好的 PDF 在 %s", msg, merged), http.StatusBadGateway)
		return
	}
	id := strings.TrimSpace(string(out))
	if m := lpIDRe.FindStringSubmatch(id); m != nil {
		id = m[1]
	}
	log.Printf("送打印机：%d 页（%s），作业 %s", len(req.Pages), merged, id)
	writeJSON(w, map[string]any{"job": id, "pages": len(req.Pages), "pdf": merged})
}

// trimOld：目录里只留最新的 keep 个文件。
func trimOld(dir string, keep int) {
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) <= keep {
		return
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names) // 文件名就是时间
	for _, n := range names[:len(names)-keep] {
		os.Remove(filepath.Join(dir, n))
	}
}
