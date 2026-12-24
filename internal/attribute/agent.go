package attribute

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cjt-hue/protranscend/internal/agent"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/resolve"
	"github.com/cjt-hue/protranscend/internal/store"
)

// Agent 说明一条变化与哪个 AI 工具有关。
//
// 可信度的含义：高，进程记录直接证明；中，命令内容对得上，或来自 AI 编辑器里的终端；
// 不确定，只是当时 AI 正在执行命令，不能当成结论。
type Agent struct {
	Name    string    `json:"name"`
	Session string    `json:"session"` // 同一次会话的变化拥有相同的值
	Project string    `json:"project,omitempty"`
	Started time.Time `json:"started,omitzero"`
	Command string    `json:"command,omitempty"` // 最可能造成变化的命令，已脱敏
	Level   Level     `json:"level"`
	Text    string    `json:"text"` // 依据
}

const slack = 3 * time.Second // 日志、会话记录和快照的时间允许有这么多误差

// linkAgent 判断变化是否由 AI 工具造成。第 1 种依据是进程关系，第 2 种是会话记录里的命令。
func (a *analyzer) linkAgent(c *model.Change, res *Result) *Agent {
	if res.Group == "windows" || c.Extra["revert"] != "" {
		return nil
	}
	w := a.findWrite(c)
	direct := w != nil && !a.isBroker(w.Image)

	var ag *Agent
	switch {
	case direct:
		ag = a.fromChain(a.chain(w.GUID), High, "造成变化的程序由它启动")
	case a.roots[res.Group] != "":
		ag = a.fromChain(a.chain(a.roots[res.Group]), High, "安装程序由它启动")
	case strings.HasPrefix(res.Group, "proc:"):
		ag = a.fromChain(a.chain(strings.TrimPrefix(res.Group, "proc:")), Medium, "由系统进程代为写入，但几秒前它运行过提到这项改动的命令")
	case c.Category == model.Software:
		// 软件由系统的安装服务写入，找当时由 AI 启动的安装命令。
		for i := len(a.in.Processes) - 1; i >= 0 && ag == nil; i-- {
			p := &a.in.Processes[i]
			if !p.Started.After(c.At) && p.Started.After(c.After.Add(-15*time.Second)) && c.At.Sub(c.After) < 11*time.Minute && reInstall.MatchString(p.Command) {
				ag = a.fromChain(a.chain(p.GUID), Medium, "软件出现时，它启动的安装命令正在运行")
			}
		}
	default:
		if p := a.mentionedBy(c); p != nil {
			ag = a.fromChain(a.chain(p.GUID), Medium, "这段时间里它运行过提到这项改动的命令")
			if ag != nil {
				ag.Command = short(p.Command)
			}
		}
	}
	if direct && ag == nil {
		return nil // 日志已经证明是别的程序写的
	}

	cmd, why := a.sessionCommand(c, ag)
	if cmd == nil {
		return ag
	}
	if ag == nil {
		ag = &Agent{Name: cmd.Agent, Level: Medium, Text: why}
		if why == "" {
			ag.Level, ag.Text = Unknown, "只是当时它正在执行命令，时间接近，不能当成结论"
		}
	}
	ag.Session, ag.Project = cmd.Agent+":"+cmd.Session, cmd.Project
	if why != "" || ag.Command == "" {
		ag.Command = short(cmd.Text)
	}
	return ag
}

// fromChain 在进程链里找 AI 工具；同一个工具可能嵌套启动自己，取最外层作为会话。
func (a *analyzer) fromChain(chain []*store.Process, level Level, text string) *Agent {
	var ag *Agent
	for i, p := range chain {
		name, editor := agent.Identify(p.Image, p.Command)
		if name == "" || ag != nil && name != ag.Name {
			continue
		}
		if ag == nil {
			ag = &Agent{Name: name, Level: level, Text: text}
			if editor {
				ag.Level, ag.Text = Medium, text+"；也可能是你在它的终端里手动执行的"
			}
			if i > 0 {
				ag.Command = short(chain[i-1].Command) // AI 直接启动的那个进程，通常是完整的命令
			}
		}
		ag.Session, ag.Started = "proc:"+p.GUID, p.Started
	}
	return ag
}

// mentionedBy 找出变化期间启动的、命令行提到这项改动的进程。
// 只用于日志不记录写入的类别；其他类别没有找到写入时，说明写入者可能不是它。
func (a *analyzer) mentionedBy(c *model.Change) *store.Process {
	if c.Category != model.Package && c.Category != model.Config && c.Category != model.Setting {
		return nil
	}
	for i := len(a.in.Processes) - 1; i >= 0; i-- {
		p := &a.in.Processes[i]
		if p.Started.After(c.At) || p.Started.Before(c.After.Add(-15*time.Second)) || a.isBroker(p.Image) {
			continue
		}
		if mentions(c, p.Command, "") {
			return p
		}
	}
	return nil
}

// 安装或卸载软件的命令。
var reInstall = regexp.MustCompile(`(?i)\b(winget|choco|scoop)(\.exe)?\s.*\b(install|upgrade|uninstall|remove|import)\b|\bmsiexec\b|\.msi\b|(setup|install(er)?)[\w.-]*\.exe\b|\badd-appx|\bremove-appx`)

// sessionCommand 在会话记录里找最可能造成变化的命令。why 说明命令和这项改动的联系，为空表示只有时间接近。
func (a *analyzer) sessionCommand(c *model.Change, ag *Agent) (cmd *agent.Command, why string) {
	lo, hi := c.After, c.At
	if w := a.findWrite(c); w != nil {
		lo, hi = w.At, w.At
	}
	lo, hi = lo.Add(-slack), hi.Add(slack)
	const said = "它的会话记录里，这段时间执行过提到这项改动的命令"
	var near, match, install *agent.Command
	name := strings.ToLower(strings.TrimPrefix(c.Current().Get("name"), `\`))
	for i := len(a.in.Commands) - 1; i >= 0; i-- {
		x := &a.in.Commands[i]
		if x.Start.After(hi) || x.End.Before(lo) || ag != nil && x.Agent != ag.Name {
			continue
		}
		if mentions(c, x.Text, x.File) {
			if x.File != "" || hasWord(strings.ToLower(x.Text), name) {
				return x, said // 写出了名称的命令，比只提到同一个程序的更可靠
			}
			if match == nil {
				match = x
			}
		}
		if install == nil && c.Category == model.Software && reInstall.MatchString(x.Text) {
			install = x
		}
		if near == nil {
			near = x
		}
	}
	// 两次记录隔得太久时，“当时在执行命令”没有意义。
	long := hi.Sub(lo) > 11*time.Minute
	switch {
	case match != nil:
		return match, said
	case install != nil && !long:
		return install, "软件出现时，它正在执行安装命令"
	case ag == nil && long:
		return nil, ""
	}
	return near, ""
}

// inherit 处理附带的变化：全局包带来的命令文件归到那个包，软件带来的服务等归到安装它的 AI。
func (a *analyzer) inherit(out map[int64]*Result) {
	sure := func(r *Result) bool { return r.Agent != nil && r.Agent.Level != Unknown }
	shims := map[string][]*model.Change{} // 命令文件所在的目录 → 同一次记录里变化的包
	owner := map[string]*Agent{}
	for _, c := range a.in.Changes {
		switch r := out[c.ID]; c.Category {
		case model.Package:
			it := c.Current()
			dir := ""
			switch it.Get("manager") {
			case "npm":
				dir = model.WinDir(it.Get("dir"))
			case "pip":
				dir = model.WinDir(model.WinDir(it.Get("dir"))) + `\Scripts`
			default:
				continue
			}
			k := fmt.Sprint(c.SnapID, model.NormDir(dir))
			shims[k] = append(shims[k], c)
		case model.Software:
			if c.Kind == model.Added && sure(r) {
				owner[r.Group] = r.Agent
			}
		}
	}
	for _, c := range a.in.Changes {
		r := out[c.ID]
		if c.Extra["revert"] != "" {
			continue
		}
		var from *Agent
		if c.Category == model.PathExe {
			var pkg *model.Change
			file := model.WinBase(c.Current().Get("path"))
			for _, p := range shims[fmt.Sprint(c.SnapID, model.NormDir(model.WinDir(c.Key)))] {
				if pkg == nil || hasWord(strings.ToLower(file), strings.ToLower(p.Current().Get("name"))) {
					pkg = p
				}
			}
			if pkg == nil {
				continue
			}
			if id := pkg.Extra["revert"]; id != "" { // 撤销安装时一起移除的
				out[c.ID] = revertResult(id)
				continue
			}
			if r.Level == Unknown {
				r.Source, r.Group, r.Level = "全局包 "+pkg.Current().Get("name"), "pkg:"+pkg.Key, Medium
				r.Evidence = append(r.Evidence, Evidence{Kind: "package", Score: scoreCommand, Text: "和这个包同时出现，并且位于它存放命令的文件夹"})
			}
			if sure(out[pkg.ID]) {
				from = out[pkg.ID].Agent
			}
		} else if strings.HasPrefix(r.Group, "sw:") && c.Category != model.Software && a.findWrite(c) == nil {
			from = owner[r.Group]
		}
		if from != nil && !sure(r) {
			x := *from
			x.Level, x.Text = Medium, "随它安装的软件或包一起出现"
			r.Agent = &x
		}
	}
}

// 软件名里不能说明身份的词。
var commonWords = map[string]bool{"microsoft": true, "windows": true, "version": true, "client": true, "desktop": true, "tools": true, "setup": true,
	"installer": true, "studio": true, "visual": true, "runtime": true, "update": true, "user": true, "machine": true, "system": true}

// mentions 判断一段命令是否提到了某条变化。宁可漏掉，也不要把无关命令算进来。
func mentions(c *model.Change, text, file string) bool {
	t := strings.ToLower(strings.ReplaceAll(text, "/", `\`))
	t = strings.ReplaceAll(t, `\\`, `\`)
	if t == "" {
		return false
	}
	any := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(t, w) {
				return true
			}
		}
		return false
	}
	it := c.Current()
	name := strings.ToLower(it.Get("name"))
	kind, rest, _ := strings.Cut(c.Key, `\`)
	switch c.Category {
	case model.Env:
		n := strings.ToLower(rest)
		if n != "path" {
			return hasWord(t, n)
		}
		added, removed, _ := resolve.PathDelta(expanded(c.Old), expanded(c.New))
		for _, d := range append(added, removed...) {
			if len(d) > 3 && strings.Contains(t, model.NormDir(d)) && any("path") {
				return true
			}
		}
		return hasWord(t, "path") && any("setx", "setenvironmentvariable", `\environment`, `reg add`, "itemproperty")
	case model.Software:
		if !any("install", "setup", "msiexec", "winget", "choco", "scoop", ".msi", ".exe", "remove", "upgrade") {
			return false
		}
		for _, w := range reWord.FindAllString(name, -1) {
			if len(w) >= 3 && !commonWords[w] && !unicode.IsDigit(rune(w[0])) {
				return strings.Contains(t, w) // 只看第一个有辨识度的词
			}
		}
	case model.Package:
		return hasWord(t, strings.ReplaceAll(name, "/", `\`)) || hasWord(t, strings.ReplaceAll(name, "_", "-"))
	case model.Service, model.Driver, model.Task, model.Autostart:
		if n := strings.TrimPrefix(name, `\`); len(n) >= 3 && hasWord(t, n) {
			return true
		}
		for _, p := range Targets(c) {
			if b := strings.ToLower(model.WinBase(p)); !launchers[b] && len(b) > 4 && any("schtasks", "sc ", "sc.exe", "service", "scheduledtask", `\run`) && strings.Contains(t, b) {
				return true
			}
		}
	case model.PathExe:
		b := strings.ToLower(model.WinBase(it.Get("path")))
		return strings.Contains(t, b)
	case model.Assoc:
		return hasWord(t, strings.TrimPrefix(c.Key, ".")) && any("assoc", "ftype", `\classes`, "fileexts")
	case model.Config:
		if file != "" {
			return model.NormDir(file) == model.NormDir(it.Get("path"))
		}
		base := strings.ToLower(model.WinBase(it.Get("path")))
		switch base {
		case ".gitconfig":
			return any("git config --global", "git config set --global") || strings.Contains(t, base)
		case ".npmrc":
			return any("npm config set", "npm set", "npm config delete", "pnpm config set") || strings.Contains(t, base)
		case "pip.ini":
			return any("pip config", "pip3 config") || strings.Contains(t, base)
		case ".condarc":
			return any("conda config") || strings.Contains(t, base)
		case "microsoft.powershell_profile.ps1", "profile.ps1":
			return any("$profile", base)
		case "settings.json", "config.json", "config.toml", "config", "mcp.json":
			return strings.Contains(t, strings.ToLower(model.WinBase(model.WinDir(it.Get("path"))))+`\`+base) // 名字太普通，连同上级目录一起比较
		}
		return strings.Contains(t, base)
	case model.Setting:
		switch kind {
		case "proxy":
			if rest == "winhttp" {
				return any("winhttp")
			}
			return any("proxyenable", "proxyserver", "autoconfigurl") || any("internet settings") && any("proxy")
		case "hosts":
			return strings.Contains(t, `etc\hosts`) || hasWord(t, rest) && any("hosts")
		case "dns":
			return any("dnsclientserveraddress", "netsh interface", "netsh int") && any("dns")
		case "execpolicy":
			return any("set-executionpolicy") || any("executionpolicy") && any("itemproperty", "reg add")
		}
	case model.Security:
		switch kind {
		case "firewall":
			return any("firewall") && (strings.Contains(t, name) || !any("name"))
		case "defender":
			return any("mppreference", `windows defender\exclusions`)
		case "uac":
			return any("enablelua")
		}
	}
	return false
}

func expanded(i *model.Item) string {
	if v := i.Get("expanded"); v != "" {
		return v
	}
	return i.Get("value")
}

// hasWord 要求前后都不是字母、数字或下划线，免得 FOO 匹配到 FOOBAR。
func hasWord(s, w string) bool {
	if w == "" {
		return false
	}
	part := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for from := 0; ; {
		i := strings.Index(s[from:], w)
		if i < 0 {
			return false
		}
		i += from
		before, _ := utf8.DecodeLastRuneInString(s[:i])
		after, _ := utf8.DecodeRuneInString(s[i+len(w):])
		if (i == 0 || !part(before)) && (i+len(w) == len(s) || !part(after)) {
			return true
		}
		from = i + len(w)
	}
}

// revertResult 是 whodid revert 自己造成的变化。
func revertResult(id string) *Result {
	return &Result{Source: "whodid 撤销 #" + id, Group: "revert:" + id, Level: High, Score: scoreProcess,
		Evidence: []Evidence{{Kind: "process", Score: scoreProcess, Text: fmt.Sprintf("你用 whodid revert %s 撤销了这项改动", id)}}}
}
