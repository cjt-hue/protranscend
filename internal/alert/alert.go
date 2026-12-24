// Package alert 挑出需要当场提醒用户的危险改动。
//
// 只提醒很可能让电脑出问题或降低安全性的改动：提醒太多，用户就会全部关掉。
package alert

import (
	"net"
	"net/url"
	"strings"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/resolve"
)

// Danger 返回这条变化危险在哪里；不需要提醒时返回空。listening 判断本机端口有没有程序在用。
func Danger(c *model.Change, listening func(port string) bool) string {
	if c.Derived() || c.Extra["revert"] != "" {
		return ""
	}
	kind, rest, _ := strings.Cut(c.Key, `\`)
	switch c.Category {
	case model.Env:
		if c.Kind != model.Modified || !strings.EqualFold(rest, "path") {
			return ""
		}
		val := func(i *model.Item) string { return i.Get("value") }
		if c.Old.Get("type") == "REG_EXPAND_SZ" && c.New.Get("type") == "REG_SZ" && strings.Contains(val(c.New), "%") {
			return "PATH 里的 %变量% 不再展开，对应的命令会找不到"
		}
		if n := len([]rune(val(c.New))); (n == 1023 || n == 1024) && len(val(c.Old)) > n/2 {
			return "PATH 很可能被 setx 截断了"
		}
		if _, removed, _ := resolve.PathDelta(val(c.Old), val(c.New)); len(removed) >= 3 && len(removed)*3 >= len(resolve.SplitPath(val(c.Old))) {
			return "PATH 里一大批目录不见了"
		}
	case model.Setting:
		switch kind {
		case "proxy":
			if s := c.New.Get("server"); s != "" && c.New.Get("state") != "关闭" && dead(s, listening) {
				return "代理指向本机端口，但没有程序在用它，很多软件会上不了网"
			}
		case "execpolicy":
			if v := c.New.Get("value"); strings.EqualFold(v, "Bypass") || strings.EqualFold(v, "Unrestricted") {
				return "PowerShell 现在会运行任何脚本"
			}
		}
	case model.Security:
		switch {
		case kind == "defender" && c.Kind == model.Added:
			return "杀毒软件新增了排除项，这里面的文件不再检查"
		case kind == "firewall" && c.Kind == model.Modified && c.New.Get("value") == "关闭":
			return "防火墙被关闭"
		case kind == "uac" && c.New.Get("value") == "关闭":
			return "用户账户控制被关闭"
		}
	}
	return ""
}

func dead(server string, listening func(string) bool) bool {
	for _, s := range strings.Split(server, ";") {
		if i := strings.IndexByte(s, '='); i >= 0 {
			s = s[i+1:]
		}
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			s = u.Host
		}
		host, port, err := net.SplitHostPort(s)
		if err == nil && (host == "localhost" || host == "::1" || strings.HasPrefix(host, "127.")) && !listening(port) {
			return true
		}
	}
	return false
}
