package app

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/health"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/resolve"
)

// shadowed 找出 since 之后“同一个命令名换成了另一个程序”的情况。
// 同名程序很常见，本身不是问题，所以只报最近换过的。
func shadowed(d *query.DB, since time.Time) []health.Issue {
	stem := func(p string) string {
		b := strings.ToLower(model.WinBase(p))
		if i := strings.LastIndexByte(b, '.'); i > 0 {
			b = b[:i]
		}
		return b
	}
	names := map[string]bool{}
	for _, c := range d.Changes {
		if c.When().Before(since) {
			continue
		}
		switch {
		case c.Category == model.PathExe:
			names[stem(c.Key)] = true
		case c.Category == model.Env && c.Old != nil && c.New != nil && strings.HasSuffix(strings.ToUpper(c.Key), `\PATH`):
			// PATH 里新增或调整了目录时，那些目录里的命令都可能换了人。
			added, _, reordered := resolve.PathDelta(c.Old.Get("value"), c.New.Get("value"))
			if reordered {
				added = resolve.SplitPath(c.New.Get("value"))
			}
			for _, dir := range added {
				for key := range d.State[model.PathExe] {
					if i := strings.LastIndexByte(key, '\\'); i > 0 && model.NormDir(key[:i]) == model.NormDir(dir) {
						names[stem(key)] = true
					}
				}
			}
		}
	}
	list := make([]string, 0, len(names))
	for n := range names {
		list = append(list, n)
	}
	sort.Strings(list)
	var out []health.Issue
	for _, name := range list {
		steps := resolve.History(d.State, d.Changes, name)
		if len(steps) == 0 {
			continue
		}
		s := steps[0]
		if s.Before == nil || s.After == nil || len(s.Changes) == 0 || s.Changes[0].When().Before(since) ||
			strings.EqualFold(s.Before.Path(), s.After.Path()) || len(resolve.All(d.State, name)) < 2 {
			continue
		}
		c := s.Changes[0]
		out = append(out, health.Issue{
			Title:    fmt.Sprintf("命令 %s 换成了另一个程序", name),
			Meaning:  "同名的程序有多个，现在运行的和以前不是同一个；版本不同时，原来能用的脚本和项目可能出错",
			Severity: health.Notice,
			Items:    []string{"现在：" + s.After.Path(), "以前：" + s.Before.Path()},
			Category: c.Category,
			Keys:     []string{c.Key},
		})
		if len(out) == 10 {
			break
		}
	}
	return out
}
