package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 「发送并粘贴」那一下：发的键、连的 ydotoold 都要跟小键盘 0 那条路一样。拿假的 ydotool 试，不真往窗口里按。
func TestPressPaste(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	fake := "#!/bin/sh\necho \"$YDOTOOL_SOCKET $*\" > " + out + "\n"
	if err := os.WriteFile(filepath.Join(dir, "ydotool"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if err := pressPaste(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	got := strings.TrimSpace(string(b))
	if !strings.HasSuffix(got, "/ydotool_socket key 56:1 47:1 47:0 56:0") {
		t.Fatalf("按的键不对：%q", got)
	}
	os.WriteFile(filepath.Join(dir, "ydotool"), []byte("#!/bin/sh\necho 连不上 >&2\nexit 2\n"), 0o755)
	if err := pressPaste(); err == nil || !strings.Contains(err.Error(), "连不上") {
		t.Fatalf("按不成该把原因说出来：%v", err)
	}
}
