package app

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/revert"
	"github.com/cjt-hue/protranscend/internal/store"
)

// Rescue 给“电脑突然不对劲”时用：列出最近改过、可以撤销的设置，让用户直接挑。
func (a App) Rescue(s *store.Store, sys engine.System, p Prompter) error {
	if _, err := a.Snap(s, sys, "急救"); err != nil {
		return err
	}
	d, err := Load(s)
	if err != nil {
		return err
	}
	list := rescuable(d, time.Now().Add(-14*24*time.Hour))
	if len(list) == 0 {
		fmt.Fprintln(a.Out, "最近 14 天没有记录到可以撤销的设置改动。可以运行 whodid log 查看全部变化，或 whodid checkup 体检")
		return nil
	}
	fmt.Fprintln(a.Out, "最近改过、可以撤销的设置（最新的在前）：")
	for _, c := range list {
		fmt.Fprintf(a.Out, "  #%d  %s  %s\n", c.ID, query.Clock(c.When(), d.Now), query.Describe(c))
	}
	if err := p.Allowed(); err != nil {
		return err
	}
	ids := strings.Fields(p.Ask("\n输入要撤销的编号，用空格隔开；直接按回车什么都不做："))
	if len(ids) == 0 {
		return nil
	}
	for _, x := range ids {
		n, err := strconv.ParseInt(strings.TrimPrefix(x, "#"), 10, 64)
		ok := false
		for _, c := range list {
			ok = ok || c.ID == n
		}
		if err != nil || !ok {
			return fmt.Errorf("%q 不在上面的编号里，没有改动任何东西", x)
		}
	}
	return a.Revert(s, sys, ids, p)
}

// rescuable 挑出 since 之后能直接撤销的设置改动，最新的在前，最多 15 条。
// 卸载软件和删除服务不放在这里：急救时只做能原样改回去的事。
func rescuable(d *query.DB, since time.Time) []*model.Change {
	var out []*model.Change
	for i := len(d.Changes) - 1; i >= 0 && len(out) < 15; i-- {
		c := d.Changes[i]
		switch c.Category {
		case model.Env, model.Setting, model.Autostart, model.Assoc:
		default:
			continue
		}
		if c.When().Before(since) || c.Derived() || c.Extra["revert"] != "" || d.Reverted(c.ID) != nil || revert.Supported(c) != nil {
			continue
		}
		out = append(out, c)
	}
	return out
}
