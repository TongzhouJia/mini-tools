// kbd_light —— 笔记本键盘灯的调色盘：点哪个颜色，灯就变哪个颜色，一律静止不闪。
package main

import (
	_ "embed"
	"flag"
	"fmt"
	"net/http"
	"os"
)

//go:embed index.html
var page []byte

func main() {
	port := flag.Int("port", 8100, "端口，只监听本机")
	apply := flag.Bool("apply", false, "不起页面，照上次选的颜色把灯再设一次（登录时用）")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, `kbd_light —— 笔记本键盘灯的调色盘

怎么调:
  kbd_light          起页面，默认 http://127.0.0.1:8100，点或拖着选颜色
  kbd_light -apply   照上次选的颜色再设一次就退出（kbd-static.service 登录时跑）
  kbd_light -port N  换端口

产物落哪:
  自己不存东西，颜色由 asusd 记在 /etc/asusd/aura_tuf.ron

依赖什么:
  asusctl（华硕笔记本），不用 sudo

有哪些坑:
  - 整块键盘只能是同一个颜色
  - asusd 里写着静止，开机后灯也可能在闪，所以才有 -apply
`)
	}
	flag.Parse()

	if *apply {
		if err := reapplyKbd(); err != nil {
			fmt.Fprintln(os.Stderr, "键盘灯没设上：", err)
			os.Exit(1)
		}
		return
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	})
	mux.HandleFunc("/api/kbd", handleKbd)
	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	fmt.Println("kbd_light 已启动：http://" + addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
