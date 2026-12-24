package query

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/resolve"
	"github.com/cjt-hue/protranscend/internal/revert"
)

// Session 是一次 AI 会话造成的全部变化。
type Session struct {
	Group   string    `json:"group"` // 整组撤销时用的名称
	ID      string    `json:"id,omitempty"`
	Point   time.Time `json:"restorePoint,omitzero"` // 会话开始前最近的系统还原点
	Files   int       `json:"files,omitempty"`       // 受保护的文件夹里改了多少个文件
	Agent   string    `json:"agent"`
	Project string    `json:"project,omitempty"`
	First   time.Time `json:"first"`
	Last    time.Time `json:"last"`
	Entries []Entry   `json:"entries"`
}

// AIAnswer 是 whodid ai 的结果。
type AIAnswer struct {
	Sessions []*Session `json:"sessions"`
	Possible []Entry    `json:"possible,omitempty"` // 只是时间接近，不能算在 AI 头上
}

// AI 列出一段时间内由 AI 工具造成的变化，最近的会话在前。
func (d *DB) AI(since time.Time, name string) AIAnswer {
	var a AIAnswer
	// 同一个会话里相隔很久、或被用户的标记隔开的改动，多半是两件事，分开成组。
	const idle = 10 * time.Minute
	cut := func(a, b time.Time) bool {
		if b.Sub(a) > idle {
			return true
		}
		for _, m := range d.Marks {
			if m.At.After(a) && !m.At.After(b) {
				return true
			}
		}
		return false
	}
	byKey := map[string]*Session{}
	for _, c := range d.Changes {
		r := d.Results[c.ID]
		if r == nil || r.Agent == nil || c.Derived() || !c.At.After(since) {
			continue
		}
		ag := r.Agent
		if name != "" && !strings.Contains(strings.ToLower(ag.Name), strings.ToLower(name)) {
			continue
		}
		e := d.entry(c)
		if ag.Level == attribute.Unknown {
			a.Possible = append(a.Possible, e)
			continue
		}
		key := ag.Name + "\x00" + ag.Session
		s := byKey[key]
		if s == nil || cut(s.Last, c.When()) {
			s = &Session{Group: fmt.Sprint("g", c.ID), ID: ag.Session, Agent: ag.Name, First: c.When()}
			byKey[key] = s
			a.Sessions = append(a.Sessions, s)
		}
		if ag.Project != "" {
			s.Project = ag.Project
		}
		if t := c.When(); t.After(s.Last) {
			s.Last = t
		}
		s.Entries = append(s.Entries, e)
	}
	sort.SliceStable(a.Sessions, func(i, j int) bool { return a.Sessions[i].Last.After(a.Sessions[j].Last) })
	return a
}

// Reverted 返回撤销了某条变化的那次撤销；没有撤销过时为 nil。
func (d *DB) Reverted(id int64) *model.Change {
	want := fmt.Sprint(id)
	for i := len(d.Changes) - 1; i >= 0; i-- {
		if c := d.Changes[i]; c.ID > id && c.Extra["revert"] == want {
			return c
		}
	}
	return nil
}

func (p *printer) aiEntry(d *DB, e Entry, all bool) {
	c := e.Change
	p.line("  #%d %s", c.ID, e.Text)
	if c.Kind == model.Modified && c.Category != model.Config {
		if v := oldValue(c); v != "" && !strings.Contains(e.Text, v) {
			p.line("      改之前：%s", clip(v, all))
		}
	}
	ag := e.Result.Agent
	if ag.Command != "" {
		p.line("      执行的命令：%s", ag.Command)
	}
	p.line("      依据：%s（可信度：%s）", ag.Text, ag.Level.Label())
	switch {
	case d.Reverted(c.ID) != nil:
		p.line("      已经撤销")
	case c.Extra["revert"] == "" && revert.Supported(c) == nil:
		p.line("      可以撤销：whodid revert %d", c.ID)
	}
}

func clip(s string, all bool) string {
	if r := []rune(s); !all && len(r) > 200 {
		return string(r[:200]) + "…（用 whodid show 查看全部）"
	}
	return s
}

// AIText 输出 AI 改动清单。
func AIText(d *DB, a AIAnswer, since time.Time, all bool) string {
	p := &printer{now: d.Now}
	if d.First.After(since) {
		p.line("（从 %s 才开始记录，更早的变化查不到）", Clock(d.First, d.Now))
	}
	if len(a.Sessions) == 0 {
		p.line("没有发现由 AI 工具造成的变化")
	}
	for _, s := range a.Sessions {
		p.line("")
		head := s.Agent
		if s.Project != "" {
			head += "，在 " + s.Project
		}
		when := Clock(s.First, d.Now)
		if l := Clock(s.Last, d.Now); l != when {
			when += " 到 " + l
		}
		p.line("%s（%s，%d 处变化）", head, when, len(s.Entries))
		if len(s.Entries) > 1 {
			p.line("  整组撤销（可以再挑选）：whodid revert %s", s.Group)
		}
		if !s.Point.IsZero() {
			p.line("  之前的系统还原点：%s（需要整体退回时，运行 rstrui.exe 选择它）", Clock(s.Point, d.Now))
		}
		if s.Files > 0 {
			p.line("  另外改了 %d 个文件：用 whodid files 查看，用 whodid restore 恢复", s.Files)
		}
		show := s.Entries
		if !all && len(show) > 20 {
			show = show[:20]
		}
		for _, e := range show {
			p.aiEntry(d, e, all)
		}
		if n := len(s.Entries) - len(show); n > 0 {
			p.line("  还有 %d 处，加 --all 查看", n)
		}
	}
	if n := len(a.Possible); n > 0 {
		p.line("\n另外 %d 处变化发生时 AI 正在执行命令，但没有证据说明是它造成的：", n)
		show := a.Possible
		if !all && len(show) > 10 {
			show = show[len(show)-10:]
		}
		for _, e := range show {
			p.line("  #%d %s  %s", e.Change.ID, Clock(e.Change.When(), d.Now), e.Text)
		}
	}
	return strings.TrimPrefix(p.String(), "\n")
}

// 展示旧值和新值时用的属性名；没有列出的是内部信息。
var attrNames = []struct{ key, label string }{
	{"value", "内容"}, {"expanded", "展开后"}, {"type", "类型"}, {"state", "状态"}, {"server", "地址"}, {"pac", "自动配置脚本"}, {"bypass", "不走代理的地址"},
	{"version", "版本"}, {"manager", "来自"}, {"dir", "位置"}, {"location", "位置"}, {"command", "命令"}, {"path", "程序"}, {"dll", "模块"}, {"start", "启动方式"}, {"account", "运行账户"},
	{"app", "打开方式"}, {"exe", "程序"}, {"action", "动作"}, {"dir", "方向"}, {"program", "程序"}, {"ports", "端口"}, {"disabled", "已禁用"}, {"host", "下载地址"}, {"text", "内容"},
}

func oldValue(c *model.Change) string {
	for _, k := range []string{"value", "command", "version", "server"} {
		if c.Old.Get(k) != c.New.Get(k) {
			return c.Old.Get(k)
		}
	}
	return ""
}

func (p *printer) item(label string, it, other *model.Item) {
	if it == nil {
		p.line("%s：（没有）", label)
		return
	}
	p.line("%s：", label)
	seen := map[string]bool{}
	for _, a := range attrNames {
		v := it.Get(a.key)
		if seen[a.key] || v == "" || other != nil && other.Get(a.key) == v {
			continue
		}
		seen[a.key] = true
		if a.key == "disabled" {
			v = "是"
		}
		p.line("  %s：%s", a.label, strings.ReplaceAll(strings.TrimRight(v, "\r\n"), "\n", "\n    "))
	}
	if len(seen) == 0 {
		p.line("  内容不显示，因为可能含密钥")
	}
}

// ShowText 输出一条变化的全部细节。
func ShowText(d *DB, e Entry) string {
	p := &printer{now: d.Now}
	c := e.Change
	p.line("#%d %s", c.ID, e.Text)
	p.line("时间：%s", When(c, d.Now))
	p.item("改之前", c.Old, c.New)
	p.item("改之后", c.New, c.Old)
	if c.Category == model.Env && strings.HasSuffix(c.Key, `\PATH`) {
		added, removed, _ := resolve.PathDelta(pathOf(c.Old), pathOf(c.New))
		for _, x := range added {
			p.line("  + %s", x)
		}
		for _, x := range removed {
			p.line("  - %s", x)
		}
	}
	if c.Category == model.Config {
		for _, l := range DiffLines(c.Old.Get("text"), c.New.Get("text")) {
			p.line("  %s", l)
		}
	}
	p.source(e.Result, "")
	if e.Result != nil && e.Result.Agent != nil {
		ag := e.Result.Agent
		p.line("AI：%s，%s（可信度：%s）", ag.Name, ag.Text, ag.Level.Label())
		if ag.Project != "" {
			p.line("项目：%s", ag.Project)
		}
		if ag.Command != "" {
			p.line("执行的命令：%s", ag.Command)
		}
	}
	if r := d.Reverted(c.ID); r != nil {
		p.line("已经在 %s 撤销（#%d）", Clock(r.When(), d.Now), r.ID)
	}
	return p.String()
}

// Find 按编号查找一条变化。
func (d *DB) Find(id int64) (Entry, error) {
	for _, c := range d.Changes {
		if c.ID == id {
			return d.entry(c), nil
		}
	}
	return Entry{}, fmt.Errorf("没有编号为 %d 的变化", id)
}

// Match 按软件名、来源或 AI 名称查找变化。sure 是判断为它造成的，maybe 只是同一时期发生。
func (d *DB) Match(name string) (sure, maybe []Entry) {
	want := strings.ToLower(strings.TrimSpace(name))
	has := func(s string) bool { return strings.Contains(strings.ToLower(s), want) }
	groups := map[string]bool{}
	for _, c := range d.Changes {
		r := d.Results[c.ID]
		if c.Category == model.Software && has(c.Current().Get("name")) && r != nil && r.Group != "" {
			groups[r.Group] = true
		}
	}
	for _, c := range d.Changes {
		if c.Derived() || c.Extra["revert"] != "" || c.Category == model.Download {
			continue
		}
		r := d.Results[c.ID]
		switch {
		case c.Category == model.Software || c.Category == model.Package:
			if has(c.Current().Get("name")) || r != nil && groups[r.Group] {
				sure = append(sure, d.entry(c))
				continue
			}
		case r == nil:
			continue
		}
		if r == nil {
			continue
		}
		if r.Level != attribute.Unknown && (groups[r.Group] || has(r.Source)) || r.Agent != nil && r.Agent.Level != attribute.Unknown && has(r.Agent.Name) {
			sure = append(sure, d.entry(c))
			continue
		}
		if r.Agent != nil && r.Agent.Level != attribute.Unknown || d.Reverted(c.ID) != nil {
			continue // 已经知道是 AI 直接改的，或已经撤销
		}
		for _, m := range r.Maybe {
			if has(m) {
				maybe = append(maybe, d.entry(c))
				break
			}
		}
	}
	return sure, maybe
}

// DiffLines 按行比较两段文字，只列出增减的行。
func DiffLines(a, b string) []string {
	split := func(s string) []string {
		if s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n"); s == "" {
			return nil
		}
		return strings.Split(s, "\n")
	}
	x, y := split(a), split(b)
	for len(x) > 0 && len(y) > 0 && x[0] == y[0] {
		x, y = x[1:], y[1:]
	}
	for len(x) > 0 && len(y) > 0 && x[len(x)-1] == y[len(y)-1] {
		x, y = x[:len(x)-1], y[:len(y)-1]
	}
	if len(x)*len(y) > 4_000_000 { // 文件几乎全变时不值得细算
		return []string{fmt.Sprintf("（%d 行换成了 %d 行）", len(x), len(y))}
	}
	// 最长公共子序列
	n := make([][]int, len(x)+1)
	for i := range n {
		n[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				n[i][j] = n[i+1][j+1] + 1
			} else {
				n[i][j] = max(n[i+1][j], n[i][j+1])
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			i++
			j++
		case j == len(y) || i < len(x) && n[i+1][j] >= n[i][j+1]:
			out = append(out, "- "+x[i])
			i++
		default:
			out = append(out, "+ "+y[j])
			j++
		}
	}
	return out
}

// InstallDirs 返回软件的安装目录。
func InstallDirs(it *model.Item) []string { return attribute.InstallDirs(it) }
