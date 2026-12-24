package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/app"
	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/store"
)

func (a *cli) alerts() error {
	return a.withStore(func(s *store.Store, _ engine.System) error {
		switch {
		case len(a.args) == 1 && (a.args[0] == "on" || a.args[0] == "off"):
			v := ""
			if a.args[0] == "off" {
				v = "off"
			}
			a.say(map[string]string{"": "已开启危险改动的弹窗提醒", "off": "已关闭弹窗；危险改动仍会记在 whodid alerts 里"}[v])
			return s.SetMeta("alerts:off", v)
		case len(a.args) > 0:
			return errors.New("用法：whodid alerts，或 whodid alerts on、whodid alerts off")
		}
		list, err := app.Alerts(s)
		if err != nil {
			return err
		}
		return a.print(list, func() string {
			if len(list) == 0 {
				return "还没有提醒过危险改动（只有后台记录运行时才会提醒）\n"
			}
			var b strings.Builder
			for i := len(list) - 1; i >= 0; i-- {
				fmt.Fprintf(&b, "%s  %s\n", query.Clock(list[i].At, time.Now()), list[i].Text)
			}
			return b.String()
		})
	})
}
