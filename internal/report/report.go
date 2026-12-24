// Package report 把记录整理成一个自带全部样式的本机网页。它只能看，不能改电脑。
package report

import (
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/alert"
	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/health"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/resolve"
	"github.com/cjt-hue/protranscend/internal/revert"
)

//go:embed page.html
var pageHTML string

var page = template.Must(template.New("page").Parse(pageHTML))

const window = 7 * 24 * time.Hour

// Line 是时间线或清单里的一行。
type Line struct {
	Time, Text, Who, Fix string
	Bad                  bool
}

// Block 是一组行，例如一次 AI 会话。
type Block struct {
	Title, Note string
	Lines       []Line
}

// Finding 是一条体检发现。
type Finding struct {
	Level, Title, Note string
	Items              []string
}

type value struct {
	Text  string
	Class string // gone、new 或空
}

// View 是页面上的全部内容。
type View struct {
	Made, Since           string
	Headline, Lead        string
	Broken                []string
	DiffTitle             string
	BeforeHead, AfterHead string
	Before, After         []value
	WhyTitle              string
	Why                   []string
	Command               string
	Recent                []Line
	Timeline, AI          []Block
	Findings              []Finding
	TimelineN, AIN        int
}

// Build 从记录和体检结果里整理出页面内容。listening 判断本机端口有没有程序在用。
func Build(d *query.DB, issues []health.Issue, problems []*health.Problem, listening func(string) bool) View {
	since := d.Now.Add(-window)
	v := View{Made: query.Clock(d.Now, d.Now), Since: query.Clock(d.First, d.Now)}
	main := v.conclude(d, since, issues, listening)

	for _, g := range d.Log(query.LogOptions{Since: since}) {
		b := Block{Title: g.Title, Note: query.Clock(g.At, d.Now)}
		for _, e := range g.Entries {
			b.Lines = append(b.Lines, line(d, e, main))
		}
		v.TimelineN += len(b.Lines)
		v.Timeline = append(v.Timeline, b)
	}
	for _, s := range d.AI(since, "").Sessions {
		b := Block{Title: s.Agent, Note: query.Clock(s.First, d.Now)}
		if s.Project != "" {
			b.Title += "，在 " + s.Project
		}
		if len(s.Entries) > 1 {
			b.Note += "。整组撤销：whodid revert " + s.Group
		}
		for _, e := range s.Entries {
			b.Lines = append(b.Lines, line(d, e, main))
		}
		v.AIN += len(b.Lines)
		v.AI = append(v.AI, b)
	}
	for i := len(d.Changes) - 1; i >= 0 && len(v.Recent) < 8; i-- {
		c := d.Changes[i]
		if c.Derived() || c.When().Before(d.Now.Add(-3*24*time.Hour)) || c.Category == model.PathExe {
			continue
		}
		l := line(d, query.Entry{Change: c, Text: short(c), Result: d.Results[c.ID]}, main)
		if y, m, day := c.When().Local().Date(); y == d.Now.Year() && m == d.Now.Month() && day == d.Now.Day() {
			l.Time = c.When().Local().Format("15:04")
		}
		v.Recent = append(v.Recent, l)
	}

	for sev := health.Serious; sev > health.Ignore; sev-- {
		level := map[bool]string{true: "serious", false: "notice"}[sev == health.Serious]
		for _, is := range issues {
			if is.Severity == sev {
				v.Findings = append(v.Findings, Finding{level, is.Title, strings.TrimSpace(is.Meaning + " " + is.Change), is.Items})
			}
		}
		for _, p := range problems {
			if p.Severity != sev || len(v.Findings) >= 40 {
				continue
			}
			note := p.Meaning
			when := query.Clock(p.Last, d.Now)
			if p.Count > 1 {
				when = fmt.Sprintf("%d 次，最近 %s", p.Count, when)
			}
			f := Finding{level, p.Title + "（" + when + "）", note, nil}
			for _, l := range p.Links {
				f.Items = append(f.Items, "之前的改动（只是线索）："+l.Text)
			}
			v.Findings = append(v.Findings, f)
		}
	}
	return v
}

// short 是侧栏用的一行说法，细节在时间线里。
func short(c *model.Change) string {
	if c.Category == model.Env && strings.EqualFold(c.Current().Get("name"), "path") && c.Kind == model.Modified {
		return scope(c) + " PATH 被改了"
	}
	s := query.Describe(c)
	if r := []rune(s); len(r) > 48 {
		s = string(r[:48]) + "…"
	}
	return s
}

func scope(c *model.Change) string {
	if strings.HasPrefix(c.Key, model.ScopeUser+`\`) {
		return "用户"
	}
	return "系统"
}

func who(r *attribute.Result) string {
	switch {
	case r == nil:
		return ""
	case r.Agent != nil && r.Agent.Level == attribute.High:
		return r.Agent.Name
	case r.Agent != nil && r.Agent.Level == attribute.Medium:
		return r.Agent.Name + "（推测）"
	case r.Level == attribute.High:
		return r.Source
	case r.Level == attribute.Medium:
		return r.Source + "（推测）"
	}
	return "来源不确定"
}

func line(d *query.DB, e query.Entry, main int64) Line {
	l := Line{Time: query.Clock(e.Change.When(), d.Now), Text: e.Text, Who: who(e.Result), Bad: e.Change.ID == main}
	if revert.Supported(e.Change) == nil && d.Reverted(e.Change.ID) == nil {
		l.Fix = fmt.Sprintf("whodid revert %d", e.Change.ID)
	}
	return l
}

// conclude 写出第一屏的结论，返回它说的那条变化的编号（没有则为 0）。
func (v *View) conclude(d *query.DB, since time.Time, issues []health.Issue, listening func(string) bool) int64 {
	var c *model.Change
	why := ""
	for i := len(d.Changes) - 1; i >= 0; i-- {
		x := d.Changes[i]
		if x.When().Before(since) {
			continue
		}
		w := alert.Danger(x, listening)
		if w == "" || d.Reverted(x.ID) != nil {
			continue
		}
		// 后来已经改好的就不再当作现在的问题。
		if _, err := revert.Rebase(x, d.State.Find(x.Category, x.Key), d.Changes, d.Results); err != nil && !revert.Same(x.Category, d.State.Find(x.Category, x.Key), x.New) {
			continue
		}
		c, why = x, w
		break
	}
	if c == nil {
		v.Headline = "最近 7 天没有发现危险的改动"
		for _, is := range issues {
			if is.Severity == health.Serious {
				v.Headline, v.Lead = is.Title, is.Meaning
				return 0
			}
		}
		v.Lead = "从 " + v.Since + " 开始记录。哪里不对劲时，先看时间线和电脑体检。"
		return 0
	}

	r := d.Results[c.ID]
	v.Broken = broken(d, c)
	subject := query.Describe(c)
	if c.Category == model.Env {
		subject = strings.TrimPrefix(c.Current().Get("name"), " ") + " 被改了"
		if strings.EqualFold(c.Current().Get("name"), "path") {
			subject = "PATH 被改了"
			if r != nil && r.Agent != nil && r.Agent.Level == attribute.High {
				subject = r.Agent.Name + " 改了 PATH"
			}
		}
	}
	// “是因为”只在内存验证过时才说；其他情况只陈述发生了什么。
	switch {
	case len(v.Broken) > 0:
		v.Headline = fmt.Sprintf("%s 打不开，是因为 %s", strings.TrimSuffix(v.Broken[0], " 打不开"), subject)
		if len(v.Broken) > 1 {
			v.Headline = fmt.Sprintf("%s 等 %d 个命令打不开，是因为 %s", strings.TrimSuffix(v.Broken[0], " 打不开"), len(v.Broken), subject)
		}
	default:
		v.Headline = why
	}
	v.Lead = query.Clock(c.When(), d.Now) + "，" + query.Describe(c) + "。"
	if c.Category == model.Env && strings.EqualFold(c.Current().Get("name"), "path") && c.Kind == model.Modified {
		_, removed, _ := resolve.PathDelta(c.Old.Get("value"), c.New.Get("value"))
		v.Lead = fmt.Sprintf("%s，%s PATH 被改写，原来的 %d 项里少了 %d 项。", query.Clock(c.When(), d.Now), scope(c), len(resolve.SplitPath(c.Old.Get("value"))), len(removed))
	}
	if n := who(r); n != "" && n != "来源不确定" {
		v.Lead += "改它的是 " + n + "。"
	}
	v.diff(d, c)
	if r != nil && len(r.Evidence) > 0 && r.Level != attribute.Unknown {
		v.WhyTitle = "为什么认为是它（可信度：" + r.Level.Label() + "）"
		for _, e := range r.Evidence {
			v.Why = append(v.Why, e.Text)
		}
	} else {
		v.WhyTitle = "是谁改的"
		v.Why = []string{"现有记录里没有足够的证据，不能确定"}
	}
	if r != nil && r.Agent != nil && r.Agent.Level != attribute.Unknown {
		v.Why = append(v.Why, r.Agent.Text)
	}
	if revert.Supported(c) == nil {
		v.Command = fmt.Sprintf("whodid revert %d", c.ID)
	}
	return c.ID
}

func (v *View) diff(d *query.DB, c *model.Change) {
	name := c.Current().Get("name")
	v.DiffTitle = "改了什么"
	old, cur := c.Old.Get("value"), c.New.Get("value")
	if c.Category == model.Setting && c.Old.Get("server")+c.New.Get("server") != "" {
		old, cur = c.Old.Get("server"), c.New.Get("server")
	}
	if c.Category == model.Env && strings.EqualFold(name, "path") {
		v.DiffTitle = "PATH 改了什么"
		a, b := resolve.SplitPath(old), resolve.SplitPath(cur)
		has := func(list []string, x string) bool {
			for _, y := range list {
				if model.NormDir(x) == model.NormDir(y) {
					return true
				}
			}
			return false
		}
		for _, x := range a {
			class := ""
			if !has(b, x) {
				class = "gone"
			}
			v.Before = append(v.Before, value{x, class})
		}
		for _, x := range b {
			class := ""
			if !has(a, x) {
				class = "new"
			}
			v.After = append(v.After, value{x, class})
		}
		v.BeforeHead, v.AfterHead = fmt.Sprintf("改之前，%d 项", len(a)), fmt.Sprintf("现在改成的，%d 项", len(b))
		return
	}
	show := func(s string) string {
		if s == "" {
			return "（没有，或内容不显示）"
		}
		return s
	}
	v.BeforeHead, v.AfterHead = "改之前", "改之后"
	v.Before, v.After = []value{{show(old), "gone"}}, []value{{show(cur), "new"}}
}

// common 排在前面，让最常用的命令先出现。
var common = []string{"git", "python", "node", "npm", "java", "go", "ssh", "code", "pip", "docker"}

// broken 列出因为这次改动而打不开的命令。每一个都在内存里验证过：只撤掉这项改动就能找回来。
func broken(d *query.DB, c *model.Change) []string {
	if c.Category != model.Env {
		return nil
	}
	gone := map[string]bool{}
	for _, x := range d.Changes {
		if x.SnapID == c.SnapID && x.Category == model.PathExe && x.Kind == model.Removed {
			b := strings.ToLower(model.WinBase(x.Key))
			if i := strings.LastIndexByte(b, '.'); i > 0 {
				gone[b[:i]] = true
			}
		}
	}
	var names []string
	for n := range gone {
		names = append(names, n)
	}
	rank := func(n string) int {
		for i, x := range common {
			if x == n {
				return i
			}
		}
		return len(common)
	}
	sort.Slice(names, func(i, j int) bool {
		if a, b := rank(names[i]), rank(names[j]); a != b {
			return a < b
		}
		return names[i] < names[j]
	})
	var out []string
	for i, n := range names {
		if i >= 60 || len(out) == 8 {
			break
		}
		a := d.Cmd(n, "")
		if a.Now != nil || len(a.Steps) == 0 || !strings.HasPrefix(a.Steps[0].Undo, "已在内存里验证") {
			continue
		}
		for _, e := range a.Steps[0].Causes {
			if e.Change.ID == c.ID {
				out = append(out, n+" 打不开")
				break
			}
		}
	}
	return out
}

// Write 把页面写出来。所有内容都经过 HTML 转义：软件名、命令行来自电脑上的其他程序。
func Write(w io.Writer, v View) error { return page.Execute(w, v) }
