package health

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/resolve"
)

// Issue 是现在的环境里存在的一个问题。
type Issue struct {
	Title    string   `json:"title"`
	Meaning  string   `json:"meaning,omitempty"`
	Severity Severity `json:"severity"`
	Items    []string `json:"items,omitempty"`

	Category model.Category `json:"-"` // 用来查找是哪次变化造成的
	Keys     []string       `json:"-"`
	Change   string         `json:"change,omitempty"`
}

// Probe 查看文件和端口，测试时可以替换。
type Probe struct {
	Exists    func(path string) bool
	Listening func(port string) bool // 本机有没有程序在用这个端口
	Homes     map[string]string      // 名称以 _HOME 结尾的环境变量
	Pending   []string               // 要等重启才会完成的更新和文件替换
}

// Check 检查当前状态里常见的环境问题。
func Check(st model.State, p Probe) []Issue {
	var out []Issue
	// PATH
	dirs := map[string]int{}
	var missing, twice []string
	for _, e := range resolve.PathEntries(st) {
		k := model.NormDir(e.Dir)
		if dirs[k]++; dirs[k] == 2 {
			twice = append(twice, e.Dir)
		}
		if dirs[k] == 1 && !strings.Contains(e.Dir, "%") && model.WinAbs(e.Dir) && !p.Exists(e.Dir) {
			missing = append(missing, e.Dir)
		}
	}
	for _, scope := range []string{"system", "user"} {
		k := scope + `\PATH`
		if it := st.Find(model.Env, k); it != nil && it.Get("type") == "REG_SZ" && strings.Contains(it.Get("value"), "%") {
			out = append(out, Issue{Title: map[string]string{"system": "系统", "user": "用户"}[scope] + " PATH 的类型不对，里面的 %变量% 不会展开", Severity: Serious,
				Meaning: "用到变量的那些目录全部失效，里面的命令会找不到", Category: model.Env, Keys: []string{k}})
		}
	}
	for _, scope := range []string{"system", "user"} {
		// setx 会在 1024 个字符处截断，之后的目录全部丢失，最后一项往往只剩半截。
		k := scope + `\PATH`
		it := st.Find(model.Env, k)
		if n := len([]rune(it.Get("value"))); n == 1023 || n == 1024 {
			out = append(out, Issue{Title: map[string]string{"system": "系统", "user": "用户"}[scope] + " PATH 正好在 1024 个字符处断开，很可能被 setx 截断过", Severity: Serious,
				Meaning: "后面的目录都丢了，其中的命令会找不到", Category: model.Env, Keys: []string{k}})
		}
	}
	if len(missing) > 0 {
		out = append(out, Issue{Title: fmt.Sprintf("PATH 里有 %d 个目录已经不存在", len(missing)), Severity: Ignore, Items: missing, Meaning: "通常是卸载软件后留下的，一般不影响使用"})
	}
	if len(twice) > 0 {
		out = append(out, Issue{Title: fmt.Sprintf("PATH 里有 %d 个目录重复", len(twice)), Severity: Ignore, Items: twice, Meaning: "不影响使用，但会让 PATH 越来越长"})
	}
	var homes []string
	for n, v := range p.Homes {
		if model.WinAbs(v) && !p.Exists(v) {
			homes = append(homes, n+" → "+v)
		}
	}
	if len(homes) > 0 {
		out = append(out, Issue{Title: "有环境变量指向不存在的目录", Severity: Notice, Items: homes, Meaning: "用到它们的开发工具会报错"})
	}

	if len(p.Pending) > 0 {
		out = append(out, Issue{Title: "有更新或文件替换要等重启后才会完成", Severity: Notice, Items: p.Pending, Meaning: "刚装完或刚卸载的软件行为异常时，先重启再判断"})
	}

	// 代理
	for k, it := range st[model.Setting] {
		if !strings.HasPrefix(k, `proxy\`) || it.Get("server") == "" || it.Get("state") != "" && it.Get("state") != "开启" {
			continue
		}
		for _, s := range strings.Split(it.Get("server"), ";") {
			if i := strings.IndexByte(s, '='); i >= 0 {
				s = s[i+1:]
			}
			if u, err := url.Parse(s); err == nil && u.Host != "" {
				s = u.Host
			}
			host, port, err := net.SplitHostPort(s)
			if err != nil || host != "localhost" && !strings.HasPrefix(host, "127.") && host != "::1" || p.Listening(port) {
				continue
			}
			out = append(out, Issue{Title: it.Get("name") + "指向本机的 " + port + " 端口，但没有程序在用这个端口", Severity: Serious, Category: model.Setting, Keys: []string{k},
				Meaning: "浏览器和很多软件会因此上不了网。常见原因是代理软件退出时没有把设置改回去"})
			break
		}
	}

	// 找不到程序的自启项、服务、计划任务
	for _, x := range []struct {
		cat   model.Category
		title string
		sev   Severity
	}{{model.Service, "个后台服务的程序已经不存在", Notice}, {model.Autostart, "个自启项的程序已经不存在", Notice}, {model.Task, "个计划任务的程序已经不存在", Ignore}} {
		var items, keys []string
		for k, it := range st[x.cat] {
			if it.Get("start") == "禁用" {
				continue
			}
			for _, f := range attribute.Targets(&model.Change{Category: x.cat, Key: k, Kind: model.Added, New: it}) {
				if model.WinAbs(f) && !strings.HasPrefix(f, `\\`) && !strings.Contains(f, "%") && !p.Exists(f) {
					items = append(items, it.Get("name")+"："+f)
					keys = append(keys, k)
				}
				break // 第一个是程序，后面的是参数
			}
		}
		if len(items) > 0 {
			out = append(out, Issue{Title: fmt.Sprintf("%d %s", len(items), x.title), Severity: x.sev, Items: items, Category: x.cat, Keys: keys, Meaning: "通常是软件没有卸载干净"})
		}
	}
	return out
}
