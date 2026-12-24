// Package revert 决定一条变化能不能安全地撤销。这里只有判断，真正写入由 platform 完成。
//
// 设置和配置文件直接写回旧值；软件和全局包交给它们自己的卸载程序。
package revert

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/resolve"
)

// Supported 判断这类变化能不能撤销；不能时说明原因和应该怎么做。
func Supported(c *model.Change) error {
	switch c.Category {
	case model.Env:
		if c.Derived() {
			return errors.New("它的内容没有改，只是引用的另一个变量变了；请撤销那个变量的改动")
		}
		return nil
	case model.Autostart:
		if c.Current().Get("file") != "" && c.Kind != model.Added {
			return errors.New("启动文件夹里被删除或替换的快捷方式没有备份，不能恢复")
		}
		return nil
	case model.Assoc:
		if c.Old.Get("choice") != c.New.Get("choice") {
			return errors.New("Windows 不允许程序修改你在系统设置里选择的默认应用；请打开“设置 > 应用 > 默认应用”手动改回")
		}
		if c.Old.Get("class") == c.New.Get("class") {
			return errors.New("它是由所有用户共用的登记决定的，不能只改回这一项；请打开“设置 > 应用 > 默认应用”重新选择")
		}
		return nil
	case model.Setting:
		kind, _, _ := strings.Cut(c.Key, `\`)
		switch kind {
		case "dns":
			return errors.New("请在网络设置里参考旧值手动改回 DNS")
		case "link":
			return errors.New("这是目录链接，多由 nvm 之类的版本管理工具维护；请用那个工具切换回原来的版本")
		}
		return nil
	case model.Config:
		if c.Current().Get("text") == "" && c.Current().Get("hash") == "" {
			return errors.New("没有保存这个文件的旧内容")
		}
		return nil
	case model.Software:
		if c.Kind == model.Added {
			return nil
		}
		return errors.New("只能卸载新装的软件；升级或已卸载的软件请重新安装需要的版本")
	case model.Package:
		_, err := packageCommand(c)
		return err
	case model.Service, model.Task:
		if c.Kind == model.Added {
			return nil
		}
		return fmt.Errorf("%s被删除或修改后，只能参考旧值手动改回", c.Category.Label())
	case model.Driver:
		return errors.New("直接移除驱动可能导致蓝屏，请使用设备管理器或对应软件的卸载程序")
	}
	return fmt.Errorf("还不支持撤销%s的变化，可以参考旧值手动改回", c.Category.Label())
}

// 每一类用来判断“是不是同一个值”的属性。其余属性由它们推导而来，或只用于展示。
var identity = map[model.Category][]string{
	model.Env:       {"value", "hash", "type"},
	model.Autostart: {"raw", "type", "file", "disabled"},
	model.Assoc:     {"choice", "class"},
	model.Setting:   {"state", "raw", "bypass", "server", "value"},
	model.Config:    {"hash"},
	model.Software:  {"name", "version"},
	model.Package:   {"version"},
	model.Service:   {"path", "dll"},
	model.Task:      {"command"},
}

// Same 判断两个对象对撤销来说是不是同一个值。
func Same(cat model.Category, a, b *model.Item) bool {
	if a == nil || b == nil {
		return a == b
	}
	for _, k := range identity[cat] {
		if a.Get(k) != b.Get(k) {
			return false
		}
	}
	return true
}

// Check 确认现在的值仍然是这条变化留下的。之后又被改过时不能覆盖，否则会丢掉更新的内容。
func Check(c *model.Change, now *model.Item, changes []*model.Change, results map[int64]*attribute.Result) error {
	if err := Supported(c); err != nil {
		return err
	}
	if Same(c.Category, now, c.New) {
		return nil
	}
	if Same(c.Category, now, c.Old) {
		return errors.New("现在的值已经和改动之前一样，不需要撤销")
	}
	msg := "这个值后来又被改过，直接撤销会丢掉后来的内容"
	for i := len(changes) - 1; i >= 0; i-- {
		l := changes[i]
		if l.Category != c.Category || l.Key != c.Key || l.ID <= c.ID {
			continue
		}
		msg += fmt.Sprintf("：最近一次是 #%d", l.ID)
		if r := results[l.ID]; r != nil && r.Source != "" {
			msg += "（" + r.Source + "）"
		}
		msg += fmt.Sprintf("。可以先看 whodid show %d，再决定从最近的开始逐条撤销，或手动合并", l.ID)
		break
	}
	return errors.New(msg)
}

// Rebase 让撤销适应现在的值，返回实际要执行的变化（New 是现在的值，Old 是要写回的值）。
//
// 多数类别要求现在的值就是这条变化留下的。PATH 是许多软件共用的列表，之后别的软件正常加进去一项
// 不应该算冲突，所以按条目处理：只去掉这次加的，补回这次删的，其余保持现在的样子。
func Rebase(c *model.Change, now *model.Item, changes []*model.Change, results map[int64]*attribute.Result) (*model.Change, error) {
	err := Check(c, now, changes, results)
	if err == nil {
		return c, nil
	}
	if c.Category != model.Env || !strings.HasSuffix(c.Key, `\PATH`) || c.Kind != model.Modified || now == nil || Same(c.Category, now, c.Old) || Supported(c) != nil {
		return nil, err
	}
	typ := now.Get("type")
	if c.Old.Get("type") != c.New.Get("type") && typ == c.New.Get("type") {
		typ = c.Old.Get("type")
	}
	v, ok := MergePath(c.Old.Get("value"), c.New.Get("value"), now.Get("value"))
	if !ok {
		return nil, err
	}
	if v == now.Get("value") && typ == now.Get("type") {
		return nil, errors.New("这次改动留下的内容已经不在了，不需要撤销")
	}
	item := func(value, typ string) *model.Item {
		return &model.Item{Key: c.Key, Attrs: map[string]string{"name": now.Get("name"), "value": value, "type": typ}}
	}
	m := *c
	m.New, m.Old = now, item(v, typ)
	return &m, nil
}

// MergePath 从现在的 PATH 里撤掉“旧 → 新”这次改动。只调整过顺序时无法合并，ok 为 false。
func MergePath(old, new, now string) (string, bool) {
	o, n, cur := resolve.SplitPath(old), resolve.SplitPath(new), resolve.SplitPath(now)
	has := func(list []string, d string) int {
		for i, x := range list {
			if model.NormDir(x) == model.NormDir(d) {
				return i
			}
		}
		return -1
	}
	added, removed, reordered := resolve.PathDelta(old, new)
	if reordered || len(added)+len(removed) == 0 {
		return "", false
	}
	for _, d := range added {
		if i := has(cur, d); i >= 0 {
			cur = append(cur[:i:i], cur[i+1:]...)
		}
	}
	for _, d := range removed {
		if has(cur, d) >= 0 {
			continue
		}
		// 放回原来的邻居旁边：PATH 的先后决定运行哪一个同名命令。
		at := -1
		for i := has(o, d) - 1; i >= 0 && at < 0; i-- {
			if j := has(cur, o[i]); j >= 0 {
				at = j + 1
			}
		}
		for i := has(o, d) + 1; i < len(o) && at < 0; i++ {
			at = has(cur, o[i])
		}
		if at < 0 {
			at = 0 // 原来的内容一项都不剩，说明后来加的都是新的，旧内容应排在前面
			for at < len(cur) && has(n, cur[at]) < 0 && has(removed, cur[at]) >= 0 {
				at++
			}
		}
		cur = append(cur[:at:at], append([]string{d}, cur[at:]...)...)
	}
	return strings.Join(cur, ";"), true
}

// Inverse 返回撤销时要执行的反向变化，用来预览。
func Inverse(c *model.Change) *model.Change {
	kind := map[model.Kind]model.Kind{model.Added: model.Removed, model.Removed: model.Added, model.Modified: model.Modified}[c.Kind]
	return &model.Change{Category: c.Category, Key: c.Key, Kind: kind, Old: c.New, New: c.Old}
}

// NeedsAdmin 判断写回这个位置是否需要管理员权限。
func NeedsAdmin(c *model.Change) bool {
	switch c.Category {
	case model.Env:
		return strings.HasPrefix(c.Key, model.ScopeSystem+`\`)
	case model.Autostart:
		return strings.HasPrefix(c.Key, "hklm") || strings.HasPrefix(c.Key, "startup-common")
	case model.Setting:
		return strings.HasPrefix(c.Key, `hosts\`) || c.Key == `proxy\winhttp` || c.Key == `execpolicy\machine`
	case model.Service, model.Task:
		return true
	case model.Package:
		return c.Current().Get("manager") == "choco"
	}
	return false
}

var (
	rePackage = regexp.MustCompile(`^@?[A-Za-z0-9][\w.-]*(/[A-Za-z0-9][\w.-]*)?$`)
	reVersion = regexp.MustCompile(`^[0-9][\w.+-]*$`)
)

// packageCommand 给出撤销全局包变化的命令。名称和版本来自磁盘，先检查格式，避免被当成选项或别的命令。
func packageCommand(c *model.Change) ([]string, error) {
	it := c.Current()
	name, dir, old := it.Get("name"), it.Get("dir"), c.Old.Get("version")
	if !rePackage.MatchString(name) || old != "" && !reVersion.MatchString(old) {
		return nil, errors.New("包的名称或版本格式不常见，请手动处理")
	}
	remove := c.Kind == model.Added
	switch m := it.Get("manager"); m {
	case "npm":
		args := []string{"npm", "--prefix", model.WinDir(dir), "-g"}
		if remove {
			return append(args, "uninstall", name), nil
		}
		return append(args, "install", name+"@"+old), nil
	case "pip":
		python := model.WinDir(model.WinDir(dir)) + `\python.exe` // …\Lib\site-packages 往上两级
		if !strings.EqualFold(model.WinBase(model.WinDir(dir)), "Lib") {
			return nil, errors.New("这个包装在用户目录，请用对应的 python -m pip 处理")
		}
		if remove {
			return []string{python, "-m", "pip", "uninstall", "-y", name}, nil
		}
		return []string{python, "-m", "pip", "install", name + "==" + old}, nil
	default:
		if !remove {
			return nil, errors.New("请用对应的包管理器装回原来的版本")
		}
		cmd := map[string][]string{"cargo": {"cargo", "uninstall"}, "dotnet": {"dotnet", "tool", "uninstall", "-g"}, "uv": {"uv", "tool", "uninstall"},
			"pipx": {"pipx", "uninstall"}, "scoop": {"scoop", "uninstall"}, "choco": {"choco", "uninstall", "-y"},
			"vscode": {"code", "--uninstall-extension"}, "cursor": {"cursor", "--uninstall-extension"}}[m]
		if cmd == nil {
			return nil, errors.New("不认识这个包管理器")
		}
		return append(cmd, name), nil
	}
}

// Command 返回撤销时要运行的命令；直接写回旧值、或使用卸载程序的变化返回 nil。
func Command(c *model.Change) []string {
	switch c.Category {
	case model.Package:
		cmd, _ := packageCommand(c)
		return cmd
	case model.Service:
		return []string{"sc.exe", "delete", c.Current().Get("name")}
	case model.Task:
		return []string{"schtasks.exe", "/delete", "/f", "/tn", c.Current().Get("name")}
	}
	return nil
}

// Owned 判断服务或计划任务是不是某个软件安装时带来的。这种情况应当卸载那个软件，而不是单独删掉它的一部分。
func Owned(c *model.Change, r *attribute.Result) bool {
	return (c.Category == model.Service || c.Category == model.Task) && r != nil && strings.HasPrefix(r.Group, "sw:")
}

// EditHosts 把一个域名改回指定地址；ip 为空时删掉它。其余内容和注释保持不变。
func EditHosts(text, host, ip string) string {
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		body, comment, has := strings.Cut(line, "#")
		f := strings.Fields(body)
		var keep []string
		found := false
		for i, w := range f {
			if i > 0 && strings.EqualFold(w, host) {
				found = true
				continue
			}
			keep = append(keep, w)
		}
		if !found {
			out = append(out, line)
			continue
		}
		if len(keep) < 2 {
			continue
		}
		line = strings.Join(keep, " ")
		if has {
			line += " #" + comment
		}
		out = append(out, line)
	}
	s := strings.Join(out, eol)
	if ip != "" {
		if s != "" && !strings.HasSuffix(s, eol) {
			s += eol
		}
		s += ip + " " + host + eol
	}
	return s
}
