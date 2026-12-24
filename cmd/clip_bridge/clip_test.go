package main

import "testing"

func TestIsImage(t *testing.T) {
	for _, c := range []struct {
		name, mime string
		want       bool
	}{
		{"IMG_1.jpg", "image/jpeg", true},
		{"Screenshot.png", "image/png", true},
		{"IMG_2.JPG", "application/octet-stream", true}, // 有的手机不报类型
		{"IMG_3.png", "", true},
		{"讲义.pdf", "application/pdf", false},
		{"a.mp4", "video/mp4", false},
		{"没后缀", "application/octet-stream", false},
	} {
		if got := isImage(Item{Type: "file", Name: c.name, Mime: c.mime}); got != c.want {
			t.Errorf("%s（%s）：得到 %v", c.name, c.mime, got)
		}
	}
	if isImage(Item{Type: "text", Name: "x.png"}) {
		t.Error("文字条目不该算图片")
	}
}

// 不是 Pixel 传的（电脑自己、华为）、没有图的，都不碰剪贴板。
func TestUploadToClipboardLeavesAlone(t *testing.T) {
	for _, items := range [][]Item{
		{{Type: "file", Name: "a.png", Mime: "image/png", From: "127.0.0.1"}},
		{{Type: "file", Name: "a.png", Mime: "image/png", From: "192.168.1.91"}},
		{{Type: "file", Name: "a.jpg", Mime: "image/jpeg", From: "192.168.1.12"}},
		{{Type: "file", Name: "a.pdf", Mime: "application/pdf", From: "192.168.1.92"}},
		nil,
	} {
		if name, err := uploadToClipboard(items); name != "" || err != nil {
			t.Errorf("%v：得到 %q %v", items, name, err)
		}
	}
}
