package main

import (
	"fmt"
	"github.com/cjt-hue/protranscend/internal/app"
	"os"
	"strings"
	"testing"
	"time"
)

// TestRealRevert 真实地执行一次撤销，回答由环境变量给出。只供 test 目录里的脚本在一次性的测试机器上使用；
// 正式的程序没有这样的入口，必须由用户在终端里确认。
func TestRealRevert(t *testing.T) {
	args := os.Getenv("WHODID_TEST_REVERT")
	if args == "" {
		t.Skip("只在测试脚本里运行")
	}
	answers := strings.Split(os.Getenv("WHODID_TEST_ANSWERS"), "|")
	a := &cli{out: os.Stdout, warn: os.Stderr, args: strings.Split(args, "|")}
	err := a.revert(app.Prompter{Quiet: true, Wait: 2 * time.Minute, Allowed: func() error { return nil }, Ask: func(q string) string {
		if len(answers) == 0 {
			return ""
		}
		s := answers[0]
		answers = answers[1:]
		fmt.Println(q + s)
		return s
	}})
	if err != nil {
		t.Fatal(err)
	}
}
