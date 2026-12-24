package main

import (
	"fmt"

	"github.com/cjt-hue/protranscend/internal/app"
	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/store"
)

// rescue 多半是从开始菜单或 Win+R 打开的，所以结束前要停住，否则窗口一闪就没了。
func (a *cli) rescue(p app.Prompter) error {
	err := a.withStore(func(s *store.Store, sys engine.System) error { return a.core().Rescue(s, sys, p) })
	if err != nil {
		fmt.Fprintln(a.out, "出错了：", err)
	}
	p.Ask("\n按回车关闭")
	return err
}
