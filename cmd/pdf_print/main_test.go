package main

import (
	"sort"
	"strings"
	"testing"
)

func TestNatLess(t *testing.T) {
	in := []string{"第10课.pdf", "第2课.pdf", "第1课.pdf", "a.pdf", "第02课b.pdf", "B.pdf", "第2课a.pdf"}
	sort.Slice(in, func(i, j int) bool { return natLess(in[i], in[j]) })
	want := "a.pdf B.pdf 第1课.pdf 第2课.pdf 第2课a.pdf 第02课b.pdf 第10课.pdf"
	if got := strings.Join(in, " "); got != want {
		t.Fatalf("排序不对：\n得到 %s\n应该 %s", got, want)
	}
}
