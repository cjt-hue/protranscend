package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/app"
	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/platform"
	"github.com/cjt-hue/protranscend/internal/store"
)

// console 在终端里向用户提问；只有用户本人操作时才允许继续。
func console() app.Prompter {
	in := bufio.NewReader(os.Stdin)
	return app.Prompter{Allowed: platform.Interactive, Wait: 10 * time.Minute, Ask: func(q string) string {
		fmt.Print(q)
		s, _ := in.ReadString('\n')
		return strings.TrimSpace(s)
	}}
}

func (a *cli) revert(p app.Prompter) error {
	if len(a.args) == 0 {
		return errors.New("需要写明撤销什么：编号（例如 whodid revert 42 43），或软件、AI 工具的名称（例如 whodid revert Anaconda）")
	}
	if err := p.Allowed(); err != nil {
		return err
	}
	return a.withStore(func(s *store.Store, sys engine.System) error {
		return a.core().Revert(s, sys, a.args, p)
	})
}
