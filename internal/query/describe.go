// Package query 回答用户的问题，并把结果写成容易看懂的中文。
package query

import (
	"fmt"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/resolve"
)

// Clock 把时间写成适合阅读的形式；不是今年的才带年份。
func Clock(t, now time.Time) string {
	t = t.Local()
	if t.Year() != now.Local().Year() {
		return t.Format("2006-01-02 15:04")
	}
	return t.Format("01-02 15:04")
}

// When 描述变化的发生时间。没有精确时间、且两次记录间隔较长时给出范围，不假装精确。
func When(c *model.Change, now time.Time) string {
	if c.Exact.IsZero() && c.At.Sub(c.After) > 15*time.Minute {
		return Clock(c.After, now) + " 到 " + Clock(c.At, now) + " 之间"
	}
	return Clock(c.When(), now)
}

func pathOf(i *model.Item) string {
	if v := i.Get("expanded"); v != "" {
		return v
	}
	return i.Get("value")
}

var scopes = map[string]string{model.ScopeSystem: "系统", model.ScopeUser: "用户"}

func arrow(a, b string) string {
	if a == "" {
		a = "（无）"
	}
	if b == "" {
		b = "（无）"
	}
	return a + " → " + b
}

// Describe 用一句话说明一条变化。
func Describe(c *model.Change) string {
	it := c.Current()
	name := it.Get("name")
	verb := map[model.Kind]string{model.Added: "新增", model.Removed: "移除", model.Modified: "修改"}[c.Kind]
	attr := func(label, key string) string {
		if c.Kind == model.Modified && c.Old.Get(key) != c.New.Get(key) {
			return "，" + label + " " + arrow(c.Old.Get(key), c.New.Get(key))
		}
		return ""
	}
	toggled := func() string {
		if c.Kind == model.Modified && c.Old.Get("disabled") != c.New.Get("disabled") {
			if c.New.Get("disabled") != "" {
				return "，已被禁用"
			}
			return "，已被启用"
		}
		return ""
	}
	switch c.Category {
	case model.Software:
		switch {
		case c.Kind == model.Added:
			return strings.TrimSpace("安装软件 " + name + " " + it.Get("version"))
		case c.Kind == model.Removed:
			return strings.TrimSpace("卸载软件 " + name + " " + it.Get("version"))
		case c.Old.Get("version") != c.New.Get("version"):
			return "更新软件 " + name + "，" + arrow(c.Old.Get("version"), c.New.Get("version"))
		}
		return "软件 " + name + " 的登记信息有改动"
	case model.Env:
		return describeEnv(c, name, verb)
	case model.PathExe:
		p := it.Get("path")
		if c.Kind == model.Modified {
			if a, b := c.Old.Get("version"), c.New.Get("version"); a != b {
				return "命令文件 " + p + " 版本变化，" + arrow(a, b)
			}
			return "命令文件 " + p + " 被替换"
		}
		return verb + "命令文件 " + p
	case model.Autostart:
		s := verb + "开机自启 " + name + attr("命令", "command") + toggled()
		if c.Kind == model.Added {
			s += "：" + it.Get("command")
		}
		return s
	case model.Service, model.Driver:
		n := name
		if d := it.Get("display"); d != "" && d != name {
			n = d + "（" + name + "）"
		}
		s := verb + c.Category.Label() + " " + n + attr("程序", "path") + attr("启动方式", "start") + attr("运行账户", "account") + attr("模块", "dll")
		if c.Kind == model.Added && it.Get("path") != "" {
			s += "：" + it.Get("path")
		}
		return s
	case model.Task:
		s := verb + "计划任务 " + name + attr("命令", "command") + toggled()
		if c.Kind == model.Added && it.Get("command") != "" {
			s += "：" + it.Get("command")
		}
		return s
	case model.Assoc:
		return c.Key + " 的默认打开方式 " + arrow(app(c.Old), app(c.New))
	case model.Download:
		s := map[model.Kind]string{model.Added: "下载了", model.Removed: "删除了下载的", model.Modified: "重新下载了"}[c.Kind] + " " + model.WinBase(it.Get("path"))
		if h := it.Get("host"); h != "" && c.Kind != model.Removed {
			s += "（来自 " + h + "）"
		}
		return s
	}
	return describeDev(c, name, verb)
}

// describeDev 说明系统设置、安全设置、全局包和配置文件的变化。
func describeDev(c *model.Change, name, verb string) string {
	it := c.Current()
	kind, _, _ := strings.Cut(c.Key, `\`)
	switch c.Category {
	case model.Setting:
		switch kind {
		case "proxy":
			return name + " " + arrow(proxyText(c.Old), proxyText(c.New))
		case "hosts":
			if c.Kind == model.Modified {
				return "hosts 里 " + name + " 的地址 " + arrow(c.Old.Get("value"), c.New.Get("value"))
			}
			return "hosts " + verb + " " + name + "，指向 " + it.Get("value")
		case "link":
			if c.Kind == model.Modified {
				return "目录链接 " + name + " 的目标 " + arrow(c.Old.Get("value"), c.New.Get("value"))
			}
			return verb + "目录链接 " + name + "，指向 " + it.Get("value")
		}
		return name + " " + arrow(c.Old.Get("value"), c.New.Get("value"))
	case model.Security:
		switch kind {
		case "firewall":
			s := verb + "防火墙规则 " + name
			s += "（" + map[string]string{"Allow": "允许", "Block": "阻止"}[it.Get("action")] + map[string]string{"In": "入站", "Out": "出站"}[it.Get("dir")]
			if v := it.Get("ports"); v != "" {
				s += "，端口 " + v
			}
			if v := it.Get("program"); v != "" {
				s += "，" + v
			}
			return s + "）"
		case "defender":
			return verb + "杀毒软件排除项 " + name
		}
		return name + " " + arrow(c.Old.Get("value"), c.New.Get("value"))
	case model.Package:
		label := managers[it.Get("manager")]
		switch c.Kind {
		case model.Added:
			return strings.TrimSpace("安装 " + label + " " + name + " " + it.Get("version"))
		case model.Removed:
			return strings.TrimSpace("移除 " + label + " " + name + " " + it.Get("version"))
		}
		return label + " " + name + " 版本 " + arrow(c.Old.Get("version"), c.New.Get("version"))
	case model.Config:
		s := verb + name + "（" + it.Get("path") + "）"
		if c.Kind == model.Modified {
			var parts []string
			for _, l := range DiffLines(c.Old.Get("text"), c.New.Get("text")) {
				if len(parts) == 4 {
					parts = append(parts, "…")
					break
				}
				if r := []rune(strings.Join(strings.Fields(l), " ")); len(r) > 80 {
					l = string(r[:80]) + "…"
				} else {
					l = string(r)
				}
				parts = append(parts, l)
			}
			if len(parts) > 0 {
				s += "：" + strings.Join(parts, "；")
			}
		}
		return s
	}
	return verb + c.Key
}

var managers = map[string]string{"npm": "npm 全局包", "pip": "Python 包", "cargo": "cargo 工具", "dotnet": ".NET 工具", "uv": "uv 工具", "pipx": "pipx 工具",
	"scoop": "Scoop 软件", "choco": "Chocolatey 软件", "vscode": "VS Code 扩展", "cursor": "Cursor 扩展"}

func proxyText(i *model.Item) string {
	var parts []string
	if i.Get("server") != "" && (i.Get("state") == "" || i.Get("state") == "开启") {
		parts = append(parts, i.Get("server"))
	}
	if i.Get("pac") != "" {
		parts = append(parts, "自动配置脚本 "+i.Get("pac"))
	}
	if len(parts) == 0 {
		return "不使用代理"
	}
	return strings.Join(parts, "，")
}

func app(i *model.Item) string {
	for _, k := range []string{"app", "exe", "progid"} {
		if v := i.Get(k); v != "" {
			return v
		}
	}
	return ""
}

func describeEnv(c *model.Change, name, verb string) string {
	scope := scopes[c.Key[:strings.IndexByte(c.Key, '\\')]]
	label := scope + "环境变量 " + name
	if name = strings.ToUpper(name); name == "PATH" {
		if c.Old.Get("type") != c.New.Get("type") && c.New.Get("type") == "REG_SZ" && strings.Contains(c.New.Get("value"), "%") {
			return scope + " PATH 的类型被改成 REG_SZ，其中的 %变量% 不再展开，对应目录全部失效"
		}
		added, removed, reordered := resolve.PathDelta(pathOf(c.Old), pathOf(c.New))
		var parts []string
		if len(added) > 0 {
			where := ""
			if all := resolve.SplitPath(pathOf(c.New)); len(all) > len(added) {
				switch {
				case model.NormDir(all[0]) == model.NormDir(added[0]):
					where = "（在最前面）"
				case model.NormDir(all[len(all)-1]) == model.NormDir(added[len(added)-1]):
					where = "（在最后面）"
				}
			}
			if len(added) > 5 {
				parts = append(parts, fmt.Sprintf("新增 %d 个目录：%s 等", len(added), dirList(added[:3])))
			} else {
				parts = append(parts, "新增 "+dirList(added)+where)
			}
		}
		if len(removed) > 0 {
			if n := len(resolve.SplitPath(pathOf(c.Old))); len(removed) > 5 {
				parts = append(parts, fmt.Sprintf("原有 %d 个目录中少了 %d 个：%s 等", n, len(removed), dirList(removed[:3])))
			} else {
				parts = append(parts, "移除 "+dirList(removed))
			}
		}
		if reordered {
			parts = append(parts, "目录顺序改变")
		}
		if len(parts) == 0 {
			if c.Old.Get("value") == c.New.Get("value") {
				parts = append(parts, "内容没变，类型 "+arrow(c.Old.Get("type"), c.New.Get("type")))
			} else {
				parts = append(parts, "写法有改动，实际目录不变")
			}
		}
		s := scope + " PATH " + strings.Join(parts, "；")
		// 原文一个字没动、展开结果变了：改的是它引用的变量。不说清楚会被当成有人改过 PATH。
		if v := c.New.Get("value"); v != "" && c.Old.Get("value") == v && c.Old.Get("type") == c.New.Get("type") && pathOf(c.Old) != pathOf(c.New) {
			s = scope + " PATH 本身没有改，是它引用的变量变了；展开后" + strings.Join(parts, "；")
		}
		// setx 会把超过 1024 个字符的内容直接截断。
		if n := len([]rune(c.New.Get("value"))); n >= 1023 && n <= 1024 && len(c.Old.Get("value")) > n/2 {
			s += "；长度正好在 1024 个字符处断开，很可能是被 setx 截断了"
		}
		return s
	}
	if c.Current().Get("hash") != "" {
		if c.Kind == model.Modified {
			return label + " 的值变了（内容不显示）"
		}
		return verb + label + "（内容不显示）"
	}
	switch c.Kind {
	case model.Added:
		return fmt.Sprintf("新增%s = %s", label, c.New.Get("value"))
	case model.Removed:
		return fmt.Sprintf("移除%s（原值 %s）", label, c.Old.Get("value"))
	}
	return label + "：" + arrow(pathOf(c.Old), pathOf(c.New))
}

// dirList 列出几个目录；长得不正常的只显示开头。
func dirList(dirs []string) string {
	out := make([]string, len(dirs))
	for i, d := range dirs {
		if r := []rune(d); len(r) > 120 {
			d = string(r[:120]) + "…"
		}
		out[i] = d
	}
	return strings.Join(out, "、")
}
