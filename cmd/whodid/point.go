package main

import (
	"errors"
	"time"

	"github.com/cjt-hue/protranscend/internal/app"
	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/store"
)

func (a *cli) point() error {
	return a.withStore(func(s *store.Store, _ engine.System) error {
		if len(a.args) == 1 && (a.args[0] == "on" || a.args[0] == "off") {
			v := ""
			if a.args[0] == "off" {
				v = "off"
			}
			if err := s.SetMeta("points:auto", v); err != nil {
				return err
			}
			a.say(map[string]string{"": "已开启：增强模式下，AI 工具启动时会先建还原点", "off": "已关闭自动建还原点"}[v])
			return nil
		}
		if len(a.args) > 0 {
			return errors.New("用法：whodid point，或 whodid point on、whodid point off")
		}
		created, at, err := app.MakePoint(s)
		if err != nil {
			return err
		}
		if created {
			a.say("已建立系统还原点。需要整体退回时，运行 rstrui.exe 选择它")
		} else {
			a.say("Windows 在 24 小时内只建一个还原点，可以使用已有的：" + query.Clock(at, time.Now()))
		}
		return nil
	})
}
