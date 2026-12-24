package main

import (
	"errors"
	"path/filepath"

	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/platform"
	"github.com/cjt-hue/protranscend/internal/store"
)

// ui 生成界面并用浏览器打开；写明文件时只生成，不打开。
func (a *cli) ui() error {
	if len(a.args) > 1 {
		return errors.New("用法：whodid ui，或 whodid ui 文件路径.html")
	}
	return a.withStore(func(s *store.Store, sys engine.System) error {
		path := filepath.Join(filepath.Dir(s.Path()), "report.html")
		if len(a.args) == 1 {
			path = a.args[0]
		}
		if err := a.core().Page(s, sys, path); err != nil {
			return err
		}
		a.say("已生成 " + path)
		if len(a.args) == 1 {
			return nil
		}
		return platform.Open(path)
	})
}
