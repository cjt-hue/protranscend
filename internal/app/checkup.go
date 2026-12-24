package app

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/health"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/platform"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/revert"
	"github.com/cjt-hue/protranscend/internal/store"
)

// CheckupAnswer 是一次体检的结果。
type CheckupAnswer struct {
	Issues []health.Issue `json:"issues"`
	health.Report
}

// Checkup 记录现在的状态，然后检查当前环境和 Windows 日志里以前的错误。
func (a App) Checkup(s *store.Store, sys engine.System, since string) (ans CheckupAnswer, from, now time.Time, err error) {
	if _, err = a.Snap(s, sys, "体检"); err != nil {
		return
	}
	d, err := Load(s)
	if err != nil {
		return
	}
	if from, err = query.ParseTime(since, d.Now, nil); err != nil {
		return
	}
	ans.Issues = health.Check(d.State, Probe())
	ans.Issues = append(ans.Issues, shadowed(d, d.Now.Add(-14*24*time.Hour))...)
	for i := range ans.Issues {
		ans.Issues[i].Change = causeOf(d, ans.Issues[i])
	}
	events, oldest, warnings := platform.HealthEvents()
	for _, w := range warnings {
		fmt.Fprintln(a.Warn, "注意：", w)
	}
	ans.Report = health.Group(events, from, oldest, d.Now, installs(d, events), ownerOf(d.State))
	return ans, from, d.Now, nil
}

// Probe 读出体检需要的当前环境。
func Probe() health.Probe {
	ports := map[string]bool{}
	list, err := platform.Listeners()
	for _, s := range list {
		ports[strconv.Itoa(int(s.Local.Port()))] = true
	}
	homes := map[string]string{}
	for _, e := range os.Environ() {
		if n, v, _ := strings.Cut(e, "="); strings.HasSuffix(strings.ToUpper(n), "_HOME") {
			homes[n] = v
		}
	}
	return health.Probe{
		Exists:    func(p string) bool { _, err := os.Stat(p); return !errors.Is(err, os.ErrNotExist) }, // 没有权限查看时当作存在
		Listening: func(p string) bool { return err != nil || ports[p] },
		Homes:     homes,
		Pending:   platform.RebootPending(),
	}
}

// causeOf 说明环境问题是哪次变化造成的。安装本工具之前就有的问题查不到。
func causeOf(d *query.DB, is health.Issue) string {
	if len(is.Keys) == 0 || len(is.Keys) > 3 {
		return ""
	}
	for i := len(d.Changes) - 1; i >= 0; i-- {
		c := d.Changes[i]
		if c.Category != is.Category || c.Key != is.Keys[0] {
			continue
		}
		s := fmt.Sprintf("%s 发生的变化：#%d %s", query.Clock(c.When(), d.Now), c.ID, query.Describe(c))
		if r := d.Results[c.ID]; r != nil && r.Agent != nil && r.Agent.Level != attribute.Unknown {
			s += "，由 " + r.Agent.Name + " 造成"
		}
		if revert.Supported(c) == nil {
			s += fmt.Sprintf("。可以撤销：whodid revert %d", c.ID)
		}
		return s
	}
	return ""
}

func ownerOf(st model.State) func(string) string {
	type own struct{ dir, name string }
	var list []own
	for _, it := range st[model.Software] {
		for _, dir := range query.InstallDirs(it) {
			list = append(list, own{dir, it.Get("name")})
		}
	}
	return func(p string) string {
		best := own{}
		for _, o := range list {
			if len(o.dir) > len(best.dir) && model.Within(p, o.dir) {
				best = o
			}
		}
		return best.name
	}
}

// installs 合并三个来源的改动：Windows 日志、注册表里的安装日期、本工具的记录。
func installs(d *query.DB, events []health.Event) []health.Install {
	out := health.Installs(events)
	near := func(name string, t time.Time, day bool) bool {
		for _, o := range out {
			if strings.EqualFold(o.Name, name) && (day && o.At.Local().Format("20060102") == t.Local().Format("20060102") || o.At.Sub(t).Abs() < 10*time.Minute) {
				return true
			}
		}
		return false
	}
	for _, c := range d.Changes {
		if c.Derived() || c.Category == model.Download || c.Category == model.PathExe {
			continue
		}
		it := c.Current()
		in := health.Install{At: c.When(), Text: fmt.Sprintf("#%d %s", c.ID, query.Describe(c)), Name: it.Get("name"), Known: true}
		if c.Category == model.Software {
			in.Dirs = query.InstallDirs(it)
			if near(in.Name, in.At, false) {
				continue
			}
		}
		out = append(out, in)
	}
	for _, in := range platform.InstallDates(d.State) {
		if !near(in.Name, in.At, in.Day) {
			out = append(out, in)
		}
	}
	return out
}

// CheckupText 把体检结果写成给人看的文字。
func CheckupText(ans CheckupAnswer, from, now time.Time, all bool) string {
	var b strings.Builder
	line := func(f string, v ...any) { fmt.Fprintf(&b, f+"\n", v...) }
	hidden := 0

	line("一、现在的环境")
	shown := 0
	for sev := health.Serious; sev >= health.Ignore; sev-- {
		for _, is := range ans.Issues {
			if is.Severity != sev {
				continue
			}
			if sev == health.Ignore && !all {
				hidden++
				continue
			}
			shown++
			line("  [%s] %s", sev.Label(), is.Title)
			if is.Meaning != "" {
				line("      %s", is.Meaning)
			}
			for i, x := range is.Items {
				if i == 5 && !all {
					line("      还有 %d 个", len(is.Items)-5)
					break
				}
				line("      %s", x)
			}
			if is.Change != "" {
				line("      %s", is.Change)
			}
		}
	}
	if shown == 0 {
		line("  没有发现需要处理的问题")
	}

	line("\n二、以前报过的错误（来自 Windows 自己的日志，从 %s 起）", query.Clock(from, now))
	if ans.Oldest.After(from) {
		line("  日志最早只保留到 %s，更早的已被 Windows 清理，只能找到少量错误报告", query.Clock(ans.Oldest, now))
	}
	shown = 0
	for _, p := range ans.Problems {
		if p.Severity == health.Ignore && !all {
			hidden++
			continue
		}
		if shown++; shown > 20 && !all {
			hidden++
			continue
		}
		when := query.Clock(p.Last, now)
		if p.Count > 1 {
			when = fmt.Sprintf("%d 次，第一次 %s，最近 %s", p.Count, query.Clock(p.First, now), when)
		}
		line("  [%s] %s（%s）", p.Severity.Label(), p.Title, when)
		if p.Fixed {
			line("      后来已经成功")
		}
		if p.Meaning != "" {
			line("      含义：%s", p.Meaning)
		}
		if p.Software != "" {
			line("      属于：%s", p.Software)
		}
		if p.Detail != "" {
			line("      最近一次：%s", p.Detail)
		}
		for _, l := range p.Links {
			line("      之前的改动：%s  %s（%s）", query.Clock(l.At, now), l.Text, l.Why)
		}
	}
	if shown == 0 {
		line("  没有发现需要处理的错误")
	}
	if hidden > 0 {
		line("\n另外 %d 项影响不大或看不出影响，加 --all 查看", hidden)
	}
	line("\n“之前的改动”只是线索，不等于原因。没有写进 Windows 日志的错误（例如终端里显示的报错）查不到。")
	return b.String()
}
