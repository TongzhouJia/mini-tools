package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 别的设备传上来的图片，顺手放进这台电脑的剪贴板：传到中转站大多就是为了在电脑上粘。
// 文件照样留在列表里。电脑自己传上来的不动剪贴板——那是要给手机的。

//go:embed x11image.py
var x11imagePy string

const copyTimeout = 30 * time.Second

var copyMu sync.Mutex // 几张前后脚到，一张一张来，最后到的留在剪贴板里

// copyImage 把图片文件放进剪贴板，放好了才返回（1200 万像素的照片转成 PNG 不到一秒）。
func copyImage(path string) error {
	copyMu.Lock()
	defer copyMu.Unlock()
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	// 输出用真文件不用管道：它会留一个后台进程守着剪贴板，管道有可能等不到头（voice_clip 踩过）
	out, err := os.CreateTemp("", "clip_bridge-out-*")
	if err != nil {
		return fmt.Errorf("建不了临时文件：%v", err)
	}
	defer os.Remove(out.Name())
	defer out.Close()

	ctx, cancel := context.WithTimeout(context.Background(), copyTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-I", "-c", x11imagePy, abs) // python3-gi 只装在系统自带的这个上
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		if msg, _ := os.ReadFile(out.Name()); len(strings.TrimSpace(string(msg))) > 0 {
			lines := strings.Split(strings.TrimSpace(string(msg)), "\n")
			return errors.New(lines[len(lines)-1])
		}
		if ctx.Err() != nil {
			return errors.New("放进剪贴板超时了")
		}
		return err
	}
	return nil
}

func isImage(it Item) bool {
	if it.Type != "file" {
		return false
	}
	m := strings.ToLower(it.Mime)
	if m == "" || m == "application/octet-stream" { // 有的手机不报类型，看后缀
		m = mime.TypeByExtension(strings.ToLower(filepath.Ext(it.Name)))
	}
	return strings.HasPrefix(m, "image/")
}

// fromHere：是不是这台电脑自己传的（127.0.0.1，或者用自己的局域网地址打开页面）。
func fromHere(ip string) bool {
	p := net.ParseIP(ip)
	if p == nil {
		return false
	}
	if p.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(p) {
			return true
		}
	}
	return false
}

// uploadToClipboard：这一趟传上来的里头最后那张图放进剪贴板。返回放进去的文件名；没图、或者是电脑自己传的返回空。
func uploadToClipboard(saved []Item) (string, error) {
	for i := len(saved) - 1; i >= 0; i-- {
		it := saved[i]
		if !isImage(it) || fromHere(it.From) {
			continue
		}
		start := time.Now()
		if err := copyImage(filePath(it)); err != nil {
			log.Printf("图片没放进剪贴板 %s：%v", it.Name, err)
			return "", err
		}
		log.Printf("图片进剪贴板 %s（%s，%d 毫秒）", it.Name, humanSize(it.Size), time.Since(start).Milliseconds())
		return it.Name, nil
	}
	return "", nil
}
