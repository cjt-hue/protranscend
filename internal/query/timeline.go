package query

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/store"
)

// LogOptions 是时间线的筛选条件。
type LogOptions struct {
	Since    time.Time
	Category model.Category // 为空表示全部
	All      bool           // 包含附带变化和 Windows 自身的变化
}

// Group 是同一来源的一组变化。
type Group struct {
	Title   string          `json:"title"`
	At      time.Time       `json:"at"`
	Level   attribute.Level `json:"level"`
	Origin  string          `json:"origin,omitempty"`
	Entries []Entry         `json:"entries"`
	maybe   []string
	kind    string // source / unknown / windows / download
}

// Log 按来源分组，最近的在前。
func (d *DB) Log(o LogOptions) []*Group {
	groups := map[string]*Group{}
	var out []*Group
	for _, c := range d.Changes {
		if !c.At.After(o.Since) || o.Category != "" && c.Category != o.Category || c.Derived() && !o.All {
			continue
		}
		e := d.entry(c)
		g := Group{Title: "来源不确定", Level: attribute.Unknown, kind: "unknown"}
		key := fmt.Sprint("unknown:", c.SnapID)
		r := e.Result
		switch {
		case c.Category == model.Download:
			key, g.Title, g.kind = "download:"+c.At.Local().Format("0102"), "下载", "download"
		case r != nil && r.Level != attribute.Unknown:
			key, g.Title, g.Level, g.kind = r.Group, r.Source, r.Level, "source"
			if r.Group == "windows" {
				g.kind = "windows"
				key += c.At.Local().Format("0102")
			} else if strings.HasPrefix(r.Group, "own:") {
				key += fmt.Sprint(":", c.SnapID) // 早已安装的软件，不同时间的改动分开列
			}
		case r != nil:
			g.maybe = r.Maybe
		}
		have := groups[key]
		if have == nil {
			have = &g
			groups[key] = have
			out = append(out, have)
		}
		have.Entries = append(have.Entries, e)
		if r != nil && r.Origin != "" {
			have.Origin = r.Origin
		}
		if r != nil && r.Level == attribute.High {
			have.Level = attribute.High
		}
		if t := c.When(); t.After(have.At) {
			have.At = t
		}
	}
	rank := map[model.Category]int{}
	for i, c := range model.AllCategories {
		rank[c] = i
	}
	for _, g := range out {
		sort.SliceStable(g.Entries, func(i, j int) bool {
			return rank[g.Entries[i].Change.Category] < rank[g.Entries[j].Change.Category]
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out
}

const groupLimit = 12

// LogText 输出时间线。
func LogText(d *DB, groups []*Group, o LogOptions) string {
	p := &printer{now: d.Now}
	if d.First.After(o.Since) {
		p.line("（从 %s 才开始记录，更早的变化查不到）", Clock(d.First, d.Now))
	}
	if len(groups) == 0 {
		p.line("这段时间没有变化")
	}
	for _, g := range groups {
		p.line("")
		head := Clock(g.At, d.Now) + "  " + g.Title
		if g.kind == "source" {
			head += "（可信度：" + g.Level.Label() + "）"
		}
		if g.kind == "windows" && !o.All {
			p.line("%s：%d 项变化，加 --all 查看", head, len(g.Entries))
			continue
		}
		p.line("%s", head)
		if g.Origin != "" {
			p.line("  来自%s", g.Origin)
		}
		if g.kind == "unknown" && len(g.maybe) > 0 {
			p.line("  同一时期的安装：%s", strings.Join(g.maybe, "、"))
		}
		show := g.Entries
		if !o.All && len(show) > groupLimit {
			show = show[:groupLimit]
		}
		for i, e := range show {
			branch := "├"
			if i == len(show)-1 && len(show) == len(g.Entries) {
				branch = "└"
			}
			p.line("  %s #%d %s", branch, e.Change.ID, e.Text)
		}
		if n := len(g.Entries) - len(show); n > 0 {
			p.line("  └ 还有 %d 项，加 --all 查看", n)
		}
	}
	return strings.TrimPrefix(p.String(), "\n")
}

// Compare 对比某一时刻与现在，只列出最终仍然不同的部分。
func (d *DB) Compare(from model.State, all bool) []Entry {
	last := map[string]*model.Change{}
	for _, c := range d.Changes {
		last[string(c.Category)+"\x00"+c.Key] = c
	}
	var out []Entry
	for _, cat := range model.AllCategories {
		if from[cat] == nil { // 那时还没有记录这一类
			continue
		}
		for _, c := range model.Diff(cat, from[cat], d.State[cat]) {
			l := last[string(cat)+"\x00"+c.Key]
			if l == nil {
				continue
			}
			c.ID, c.SnapID, c.After, c.At, c.Exact, c.Extra = l.ID, l.SnapID, l.After, l.At, l.Exact, l.Extra
			if c.Derived() && !all {
				continue
			}
			out = append(out, d.entry(c))
		}
	}
	return out
}

// CompareText 输出对比结果。
func CompareText(d *DB, label string, list []Entry) string {
	p := &printer{now: d.Now}
	if len(list) == 0 {
		p.line("和%s相比，记录的内容没有任何不同", label)
		return p.String()
	}
	p.line("和%s相比，有 %d 处不同：", label, len(list))
	var cat model.Category
	for _, e := range list {
		if e.Change.Category != cat {
			cat = e.Change.Category
			p.line("\n%s", cat.Label())
		}
		src := "来源不确定"
		if e.Result != nil && e.Result.Level != attribute.Unknown {
			src = e.Result.Source + "，可信度" + e.Result.Level.Label()
		}
		p.line("  %s  %s〔%s〕", When(e.Change, d.Now), e.Text, src)
	}
	return p.String()
}

// ParseTime 解析时间写法：3d、12h、30m、today、yesterday、2026-12-24、"2026-12-24 20:30"，或某个标记的名字。
func ParseTime(s string, now time.Time, marks []store.Mark) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, m := range marks { // 最近的同名标记优先
		if m.Name == s {
			return m.At, nil
		}
	}
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch strings.ToLower(s) {
	case "today", "今天":
		return day, nil
	case "yesterday", "昨天":
		return day.AddDate(0, 0, -1), nil
	}
	for _, f := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02", "01-02 15:04", "01-02"} {
		if t, err := time.ParseInLocation(f, s, now.Location()); err == nil {
			if t.Year() == 0 {
				t = t.AddDate(now.Year(), 0, 0)
				if t.After(now) { // 一月份查询“12-30”指的是去年
					t = t.AddDate(-1, 0, 0)
				}
			}
			return t, nil
		}
	}
	var n int
	var unit string
	if c, err := fmt.Sscanf(strings.ToLower(s), "%d%s", &n, &unit); err == nil && c == 2 && n >= 0 {
		switch unit {
		case "m":
			return now.Add(-time.Duration(n) * time.Minute), nil
		case "h":
			return now.Add(-time.Duration(n) * time.Hour), nil
		case "d", "天":
			return now.AddDate(0, 0, -n), nil
		case "w", "周":
			return now.AddDate(0, 0, -7*n), nil
		}
	}
	return time.Time{}, fmt.Errorf("看不懂时间 %q，可以写成 3d、12h、yesterday、2026-12-24，或标记的名字", s)
}
