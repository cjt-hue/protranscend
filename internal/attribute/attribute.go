// Package attribute 判断每条变化是谁造成的，并给出依据和可信度。
//
// 安装程序常常请系统代劳：服务由 services.exe 登记，MSI 由 msiexec 服务执行，
// 日志里看到的“写入者”并不是真正的来源。所以这里把几类证据加在一起打分，
// 分数不够或两个候选难分高下时，宁可回答“不确定”。
package attribute

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/agent"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/resolve"
	"github.com/cjt-hue/protranscend/internal/store"
)

// Level 是可信度。
type Level string

const (
	High    Level = "high"    // 有进程或文件创建记录作为直接证据
	Medium  Level = "medium"  // 有路径等间接证据，属于推测
	Unknown Level = "unknown" // 证据不足
)

// Label 返回可信度的中文名。
func (l Level) Label() string {
	return map[Level]string{High: "高", Medium: "中（推测）", Unknown: "不确定"}[l]
}

// 各类证据的分数。只有 scoreDirect 以上才可能得到“高”。
const (
	scoreProcess = 60 // 执行写入的进程由该安装程序启动
	scoreCreated = 55 // 相关程序文件由该安装程序创建
	scorePath    = 50 // 指向的路径位于该软件目录内
	scoreCommand = 45 // 写入前刚运行过提到它的命令
	scoreBroker  = 30 // 与该软件由同一个系统代理进程写入
	scoreSigner  = 20 // 签名与发布者一致
	scoreTime    = 10 // 时间接近

	threshold = 40 // 达到此分数才下结论
	margin    = 15 // 与第二名至少相差这么多

	nearby = 3 * time.Minute
)

// Evidence 是一条依据。
type Evidence struct {
	Kind  string `json:"kind"`
	Score int    `json:"score"`
	Text  string `json:"text"`
}

// Result 是一条变化的来源判断。
type Result struct {
	Source   string     `json:"source"`          // 展示用的来源名称；不确定时为空
	Group    string     `json:"group"`           // 同一来源的变化拥有相同的 Group
	Level    Level      `json:"level"`           //
	Score    int        `json:"score"`           //
	Evidence []Evidence `json:"evidence"`        //
	Maybe    []string   `json:"maybe,omitempty"` // 不确定时，最可能的几个候选
	Exact    time.Time  `json:"exact,omitzero"`  // 日志里的精确写入时间
	Origin   string     `json:"origin,omitempty"`
	Agent    *Agent     `json:"agent,omitempty"` // 与哪个 AI 工具有关
}

// Input 是判断所需的全部数据。
type Input struct {
	Changes   []*model.Change // 需要判断的变化，以及同一时期的软件变化
	Software  model.Items     // 当前已安装的软件
	Downloads model.Items     // 下载目录里的安装包
	Processes []store.Process
	Writes    []store.Write
	Commands  []agent.Command // AI 工具在这段时间执行过的命令
	WinDir    string          // 例如 C:\Windows
}

// candidate 是一个可能的来源：一次安装/升级/卸载，或一个早已安装的软件。
type candidate struct {
	name      string
	group     string
	publisher string
	dirs      []string
	recent    bool // 是否是这段时间内的安装动作
	after, at time.Time
	snap      int64
	key       string
	root      string // 安装程序的根进程；由系统代理写入时为空
	broker    string // 代为写入的系统进程
	rootImage string
}

type analyzer struct {
	in    Input
	procs map[string]*store.Process
	roots map[string]string // 分组 → 安装程序的根进程
}

// Analyze 判断每条变化的来源，结果以变化 ID 为索引。
func Analyze(in Input) map[int64]*Result {
	a := &analyzer{in: in, procs: make(map[string]*store.Process, len(in.Processes))}
	for i := range in.Processes {
		a.procs[in.Processes[i].GUID] = &in.Processes[i]
	}
	cands := a.candidates()
	a.roots = map[string]string{}
	for _, cd := range cands {
		if cd.root != "" {
			a.roots[cd.group] = cd.root
		}
	}
	out := make(map[int64]*Result, len(in.Changes))
	for _, c := range in.Changes {
		switch {
		case c.Extra["revert"] != "":
			out[c.ID] = revertResult(c.Extra["revert"])
		case c.Category == model.Software:
			out[c.ID] = a.software(c, cands)
		default:
			out[c.ID] = a.analyze(c, cands)
		}
		out[c.ID].Agent = a.linkAgent(c, out[c.ID])
	}
	a.inherit(out)
	return out
}

func action(k model.Kind, old, new *model.Item) string {
	switch {
	case k == model.Added:
		return "安装"
	case k == model.Removed:
		return "卸载"
	case old.Get("version") != new.Get("version"):
		return "更新"
	}
	return "修改"
}

func (a *analyzer) candidates() []*candidate {
	var out []*candidate
	recent := map[string]bool{}
	for _, c := range a.in.Changes {
		if c.Category != model.Software {
			continue
		}
		it := c.Current()
		recent[c.Key] = true
		cd := &candidate{
			name: action(c.Kind, c.Old, c.New) + " " + displayName(it), group: fmt.Sprintf("sw:%d", c.ID),
			publisher: it.Get("publisher"), dirs: a.dirs(it), recent: true, after: c.After, at: c.At, snap: c.SnapID, key: c.Key,
		}
		if w := a.findWrite(c); w != nil {
			if a.isBroker(w.Image) {
				cd.broker = w.GUID
			} else {
				cd.root, cd.rootImage = a.installerRoot(w)
			}
		}
		out = append(out, cd)
	}
	merge(out)
	for k, it := range a.in.Software {
		if !recent[k] {
			out = append(out, &candidate{name: displayName(it), group: "own:" + k, publisher: it.Get("publisher"), dirs: a.dirs(it), key: k})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].recent && !out[j].recent || out[i].recent == out[j].recent && out[i].key < out[j].key
	})
	return out
}

func displayName(it *model.Item) string {
	n := it.Get("name")
	if v := it.Get("version"); v != "" && !strings.Contains(n, v) {
		n += " " + v
	}
	return n
}

// merge 把同一次安装登记的多个条目合成一组，例如 Python 会同时登记十来个组件。
func merge(cs []*candidate) {
	for i, c := range cs {
		for _, o := range cs[:i] {
			if o.group == c.group || !sameInstall(o, c) {
				continue
			}
			keep, drop := o.group, c.group
			// 组名用信息更完整的那个：有安装目录优先，其次名称更短。
			best := o
			if len(c.dirs) > 0 && len(o.dirs) == 0 || len(c.dirs) == len(o.dirs) && len(c.name) < len(o.name) {
				best = c
			}
			name := best.name
			for _, x := range cs {
				if x.group == drop {
					x.group = keep
				}
			}
			for _, x := range cs {
				if x.group == keep {
					x.name = name
				}
			}
			break
		}
	}
}

func sameInstall(a, b *candidate) bool {
	if a.root != "" && b.root != "" {
		return a.root == b.root
	}
	if a.publisher == "" || !strings.EqualFold(a.publisher, b.publisher) || a.snap != b.snap {
		return false
	}
	if len(a.dirs) > 0 && len(b.dirs) > 0 {
		return model.Within(a.dirs[0], b.dirs[0]) || model.Within(b.dirs[0], a.dirs[0])
	}
	return true
}

// dirs 推断软件的安装目录。InstallLocation 经常为空，这时用图标和卸载程序的位置代替。
func (a *analyzer) dirs(it *model.Item) []string {
	var out []string
	if d := strings.Trim(it.Get("location"), `" `); d != "" && a.specific(d) {
		return []string{d}
	}
	if d := it.Get("msidir"); d != "" {
		return []string{d}
	}
	for _, n := range []string{"icon", "uninstall"} {
		for _, p := range Paths(it.Get(n)) {
			d := model.WinDir(p)
			low := strings.ToLower(p)
			if a.specific(d) && !strings.Contains(low, `\package cache\`) && !strings.Contains(low, `\temp\`) &&
				!strings.Contains(low, `\installshield installation information\`) {
				out = append(out, d)
				break
			}
		}
	}
	if len(out) == 2 && model.NormDir(out[0]) == model.NormDir(out[1]) {
		out = out[:1]
	}
	return out
}

// InstallDirs 推断软件的安装目录，供其他包使用。
func InstallDirs(it *model.Item) []string { return (&analyzer{}).dirs(it) }

// Specific 判断一个目录是否专属于某个软件。
func Specific(dir, winDir string) bool {
	return (&analyzer{in: Input{WinDir: winDir}}).specific(dir)
}

// specific 排除多个软件共用的目录，否则“路径在目录内”毫无意义。
func (a *analyzer) specific(d string) bool {
	d = model.NormDir(d)
	if len(d) <= 3 || !strings.Contains(d, `\`) || a.inWindows(d) {
		return false
	}
	switch model.WinBase(d) {
	case "program files", "program files (x86)", "programdata", "common files", "programs", "local", "roaming", "locallow", "appdata", "downloads", "desktop", "users", "bin", "temp":
		// bin 目录可能是专属的（例如 Foo\bin），看上一级是否够具体。
		if model.WinBase(d) == "bin" {
			return a.specific(model.WinDir(d))
		}
		return false
	}
	return !strings.HasSuffix(model.WinDir(d), `:\users`) // 用户主目录
}

func (a *analyzer) inWindows(p string) bool {
	w := a.in.WinDir
	if w == "" {
		w = `C:\Windows`
	}
	return model.Within(p, w)
}

var brokers = map[string]bool{
	"msiexec.exe": true, "services.exe": true, "svchost.exe": true, "trustedinstaller.exe": true, "tiworker.exe": true,
	"dllhost.exe": true, "drvinst.exe": true, "system": true, "wmiprvse.exe": true,
}

// 这些程序会启动各种互不相关的东西，不能当作“安装程序”。
var launchers = map[string]bool{
	"explorer.exe": true, "cmd.exe": true, "powershell.exe": true, "pwsh.exe": true, "powershell_ise.exe": true, "wt.exe": true,
	"windowsterminal.exe": true, "openconsole.exe": true, "conhost.exe": true, "bash.exe": true, "sh.exe": true,
	"wininit.exe": true, "winlogon.exe": true, "userinit.exe": true, "sihost.exe": true, "taskhostw.exe": true, "taskeng.exe": true,
	"smss.exe": true, "lsass.exe": true, "runtimebroker.exe": true, "consent.exe": true, "wsmprovhost.exe": true, "sshd.exe": true,
	"chrome.exe": true, "msedge.exe": true, "firefox.exe": true, "360se.exe": true, "360chrome.exe": true, "qqbrowser.exe": true,
	"choco.exe": true, "winget.exe": true, "windowspackagemanagerserver.exe": true, "scoop.exe": true, "code.exe": true, "claude.exe": true,
	"python.exe": true, "node.exe": true,
}

func (a *analyzer) isBroker(image string) bool { return brokers[strings.ToLower(model.WinBase(image))] }

// isLauncher 判断一个进程是不是“只负责启动别人”的：名单里的程序，或 Windows 自带的程序。
func (a *analyzer) isLauncher(image string) bool {
	if n := strings.ToLower(model.WinBase(image)); launchers[n] || brokers[n] {
		return true
	}
	return a.inWindows(image)
}

// chain 返回进程自身及全部祖先。
func (a *analyzer) chain(guid string) []*store.Process {
	var out []*store.Process
	for p := a.procs[guid]; p != nil && len(out) < 64; p = a.procs[p.Parent] {
		out = append(out, p)
	}
	return out
}

// installerRoot 从写入者往上找，直到遇见负责启动它的外壳为止，得到最外层的安装程序。
func (a *analyzer) installerRoot(w *store.Write) (guid, image string) {
	guid, image = w.GUID, w.Image
	chain := a.chain(w.GUID)
	if len(chain) == 0 {
		return
	}
	for _, p := range chain[1:] {
		if a.isLauncher(p.Image) {
			break
		}
		guid, image = p.GUID, p.Image
	}
	return
}

// 变化在日志里对应的位置：注册表路径的结尾或中段，或者一个文件。
func locate(c *model.Change) (match func(string) bool, file bool) {
	name := strings.ToLower(c.Key)
	tail := name[strings.IndexByte(name, '\\')+1:]
	switch c.Category {
	case model.Env:
		user := strings.HasPrefix(name, model.ScopeUser+`\`)
		return func(t string) bool {
			return strings.HasSuffix(t, `\environment\`+tail) && user == strings.HasPrefix(t, `hku\`)
		}, false
	case model.Software:
		return func(t string) bool {
			return strings.Contains(t, `\currentversion\uninstall\`+tail+`\`) || strings.HasSuffix(t, `\currentversion\uninstall\`+tail)
		}, false
	case model.Service, model.Driver:
		return func(t string) bool { return strings.HasSuffix(t, `\services\`+name+`\imagepath`) }, false
	case model.Task:
		return func(t string) bool {
			i := strings.Index(t, `\schedule\taskcache\tree\`)
			if i < 0 {
				return false
			}
			rest := t[i+len(`\schedule\taskcache\tree`):]
			return rest == name || strings.HasPrefix(rest, name+`\`)
		}, false
	case model.Autostart:
		if p := c.Current().Get("file"); p != "" {
			p = strings.ToLower(p)
			return func(t string) bool { return t == p }, true
		}
		key, val := c.Current().Get("regkey"), strings.ToLower(c.Current().Get("name"))
		runKey := strings.ToLower(model.WinBase(key))
		return func(t string) bool { return strings.HasSuffix(t, `\`+runKey+`\`+val) }, false
	case model.Assoc:
		return func(t string) bool { return strings.Contains(t, `\fileexts\`+name+`\userchoice`) }, false
	case model.Setting:
		kind, rest, _ := strings.Cut(name, `\`)
		switch {
		case kind == "hosts":
			return func(t string) bool { return strings.HasSuffix(t, `\drivers\etc\hosts`) }, true
		case kind == "proxy" && rest == "user":
			return func(t string) bool {
				return strings.Contains(t, `\internet settings\proxy`) || strings.HasSuffix(t, `\internet settings\autoconfigurl`)
			}, false
		case kind == "proxy":
			return func(t string) bool { return strings.HasSuffix(t, `\winhttpsettings`) }, false
		case kind == "dns":
			return func(t string) bool { return strings.HasSuffix(t, `\interfaces\`+rest+`\nameserver`) }, false
		case kind == "execpolicy":
			return func(t string) bool {
				return strings.HasSuffix(t, `\executionpolicy`) && (rest == "user") == strings.HasPrefix(t, `hku\`)
			}, false
		}
	case model.Security:
		if id, ok := strings.CutPrefix(name, `firewall\`); ok {
			return func(t string) bool { return strings.HasSuffix(t, `\firewallrules\`+id) }, false
		}
		if name == "uac" {
			return func(t string) bool { return strings.HasSuffix(t, `\policies\system\enablelua`) }, false
		}
	case model.PathExe, model.Download, model.Config:
		p := strings.ToLower(c.Current().Get("path"))
		return func(t string) bool { return t == p }, true
	}
	return func(string) bool { return false }, false
}

// findWrite 找到造成这条变化的最后一次写入。
func (a *analyzer) findWrite(c *model.Change) *store.Write {
	match, file := locate(c)
	// 快照开始时间与日志时间来自同一时钟，但读取注册表需要一点时间，两端各放宽几秒。
	lo, hi := c.After.Add(-5*time.Second), c.At.Add(time.Second)
	for i := len(a.in.Writes) - 1; i >= 0; i-- {
		w := &a.in.Writes[i]
		if w.File == file && !w.At.Before(lo) && !w.At.After(hi) && match(w.Target) {
			return w
		}
	}
	return nil
}

var rePath = regexp.MustCompile(`(?i)[a-z]:\\[^"<>|*?;,]+`)

// Paths 从命令行里取出所有绝对路径。没有引号又含空格时，截到最后一个可执行扩展名为止。
func Paths(s string) []string {
	var out []string
	for _, p := range rePath.FindAllString(s, -1) {
		low := strings.ToLower(p)
		cut := -1
		for _, e := range []string{".exe", ".sys", ".dll", ".cmd", ".bat", ".ps1", ".com", ".ico", ".vbs", ".js", ".jar", ".msc"} {
			for from := 0; ; {
				i := strings.Index(low[from:], e)
				if i < 0 {
					break
				}
				end := from + i + len(e)
				if (end == len(low) || low[end] == ' ' || low[end] == '\'') && (cut < 0 || end < cut) {
					cut = end
				}
				from = end
			}
		}
		if cut > 0 {
			p = p[:cut]
		}
		if p = strings.TrimRight(p, ` '\`); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Targets 返回一条变化涉及的文件或目录，用来和安装目录比较。
func Targets(c *model.Change) []string {
	it := c.Current()
	switch c.Category {
	case model.Env:
		if strings.HasSuffix(c.Key, `\PATH`) || strings.HasSuffix(c.Key, `\PATHEXT`) {
			val := func(i *model.Item) string {
				if v := i.Get("expanded"); v != "" {
					return v
				}
				return i.Get("value")
			}
			added, removed, _ := resolve.PathDelta(val(c.Old), val(c.New))
			return append(added, removed...)
		}
		return Paths(it.Get("value"))
	case model.Service, model.Driver:
		return append(Paths(it.Get("dll")), Paths(it.Get("path"))...)
	case model.Autostart, model.Task:
		return Paths(it.Get("command"))
	case model.Assoc:
		return Paths(it.Get("exe"))
	case model.PathExe:
		return []string{it.Get("path")}
	case model.Security:
		return Paths(it.Get("program"))
	}
	return nil
}

func (a *analyzer) analyze(c *model.Change, cands []*candidate) *Result {
	targets := Targets(c)
	signer := c.Extra["signer"]
	w := a.findWrite(c)
	var chain []*store.Process
	exact := time.Time{}
	if w != nil {
		chain, exact = a.chain(w.GUID), w.At
	}
	brokered := w == nil || a.isBroker(w.Image)
	creator := a.creators(targets, c)

	type scored struct {
		c     *candidate
		score int
		ev    []Evidence
	}
	best := map[string]*scored{}
	for _, cd := range cands {
		var ev []Evidence
		add := func(kind string, score int, format string, args ...any) {
			ev = append(ev, Evidence{Kind: kind, Score: score, Text: fmt.Sprintf(format, args...)})
		}
		if cd.root != "" {
			if !brokered && has(chain, w, cd.root) {
				if w.GUID == cd.root {
					add("process", scoreProcess, "日志显示由安装程序 %s 直接写入", model.WinBase(w.Image))
				} else {
					add("process", scoreProcess, "写入它的 %s 由安装程序 %s 启动", model.WinBase(w.Image), model.WinBase(cd.rootImage))
				}
			}
			for _, cr := range creator {
				if has(a.chain(cr.GUID), cr, cd.root) {
					add("created", scoreCreated, "%s 是安装程序 %s 创建的", model.WinBase(cr.Target), model.WinBase(cd.rootImage))
					break
				}
			}
		} else if cd.broker != "" && w != nil && w.GUID == cd.broker {
			add("broker", scoreBroker, "与该软件由同一个系统进程 %s 写入", model.WinBase(w.Image))
		}
		if p, d := inside(targets, cd.dirs); p != "" {
			add("path", scorePath, "%s 位于它的安装目录 %s", p, d)
		}
		if signer != "" && samePublisher(signer, cd.publisher) {
			add("signer", scoreSigner, "程序签名（%s）与它的发布者一致", signer)
		}
		if cd.recent && len(ev) > 0 || cd.recent && w == nil {
			if gap := distance(c, cd); gap <= nearby {
				add("time", scoreTime, "与它的安装时间接近")
			}
		}
		if len(ev) == 0 {
			continue
		}
		// 早已安装的软件如果只有签名相同，说明不了什么。
		if !cd.recent && len(ev) == 1 && ev[0].Kind == "signer" {
			continue
		}
		s := &scored{c: cd, ev: ev}
		for _, e := range ev {
			s.score += e.Score
		}
		if b := best[cd.group]; b == nil || s.score > b.score {
			best[cd.group] = s
		}
	}
	ranked := make([]*scored, 0, len(best))
	for _, s := range best {
		ranked = append(ranked, s)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].c.group < ranked[j].c.group
	})

	res := &Result{Level: Unknown, Exact: exact}
	if len(ranked) > 0 && ranked[0].score >= threshold && (len(ranked) == 1 || ranked[0].score-ranked[1].score >= margin) {
		top := ranked[0]
		res.Source, res.Group, res.Score, res.Evidence, res.Level = top.c.name, top.c.group, top.score, top.ev, Medium
		for _, e := range top.ev {
			if e.Kind == "process" || e.Kind == "created" {
				res.Level = High
			}
		}
		res.Origin = a.origin(top.c.rootImage)
		return res
	}
	// 不是安装造成的，但日志里有直接写入它的程序：脚本、命令或手动修改。
	if w != nil && !brokered {
		return a.direct(res, w, chain)
	}
	if r := a.byCommand(res, c, w, cands); r != nil {
		return r
	}
	if r := a.windows(res, targets, signer); r != nil {
		return r
	}
	// 全局包、配置文件等没有写入日志，看这段时间有没有运行过提到它的命令。
	if w == nil {
		if p := a.mentionedBy(c); p != nil {
			res.Source, res.Group, res.Level, res.Score = model.WinBase(p.Image), "proc:"+p.GUID, Medium, scoreCommand
			res.Evidence = []Evidence{{Kind: "command", Score: scoreCommand, Text: "这段时间里运行过提到它的命令 " + short(p.Command)}}
			return res
		}
	}
	for _, s := range ranked {
		if len(res.Maybe) < 3 {
			res.Maybe = append(res.Maybe, s.c.name)
		}
	}
	if len(ranked) > 0 {
		res.Score, res.Evidence = ranked[0].score, ranked[0].ev
	}
	return res
}

func has(chain []*store.Process, w *store.Write, root string) bool {
	if w.GUID == root {
		return true
	}
	for _, p := range chain {
		if p.GUID == root {
			return true
		}
	}
	return false
}

// creators 找出创建目标程序文件的日志记录。
func (a *analyzer) creators(targets []string, c *model.Change) []*store.Write {
	var out []*store.Write
	for _, t := range targets {
		t = strings.ToLower(t)
		for i := len(a.in.Writes) - 1; i >= 0; i-- {
			w := &a.in.Writes[i]
			if w.File && w.At.Before(c.At.Add(time.Second)) && (w.Target == t || c.Category == model.Env && model.Within(w.Target, t)) {
				out = append(out, w)
				break
			}
		}
	}
	return out
}

func inside(paths, dirs []string) (path, dir string) {
	for _, d := range dirs {
		for _, p := range paths {
			if model.Within(p, d) {
				return p, d
			}
		}
	}
	return "", ""
}

func distance(c *model.Change, cd *candidate) time.Duration {
	switch {
	case c.After.After(cd.at):
		return c.After.Sub(cd.at)
	case cd.after.After(c.At):
		return cd.after.Sub(c.At)
	}
	return 0 // 两段时间有重叠
}

var reWord = regexp.MustCompile(`[\p{L}\p{N}]+`)

var companyNoise = map[string]bool{
	"inc": true, "llc": true, "ltd": true, "co": true, "corp": true, "corporation": true, "limited": true, "gmbh": true, "company": true,
	"the": true, "software": true, "technologies": true, "technology": true, "foundation": true, "sro": true, "s": true, "r": true, "o": true,
}

// samePublisher 比较签名者与发布者，忽略 Inc.、Ltd. 之类的后缀。
func samePublisher(a, b string) bool {
	words := func(s string) []string {
		var out []string
		for _, w := range reWord.FindAllString(strings.ToLower(s), -1) {
			if !companyNoise[w] {
				out = append(out, w)
			}
		}
		return out
	}
	x, y := words(a), words(b)
	if len(x) == 0 || len(y) == 0 {
		return false
	}
	if len(x) > len(y) {
		x, y = y, x
	}
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

func (a *analyzer) direct(res *Result, w *store.Write, chain []*store.Process) *Result {
	name := model.WinBase(w.Image)
	res.Source, res.Group, res.Level, res.Score = name, "proc:"+w.GUID, High, scoreProcess
	text := fmt.Sprintf("日志显示由 %s 写入", name)
	if len(chain) > 0 {
		if cmd := short(chain[0].Command); cmd != "" {
			text += "，命令是 " + cmd
		}
		parent := chain[0].ParentImage
		if len(chain) > 1 {
			parent = chain[1].Image
		}
		if parent != "" {
			text += "，由 " + model.WinBase(parent) + " 启动"
		}
		if strings.EqualFold(name, "rundll32.exe") || strings.EqualFold(name, "SystemPropertiesAdvanced.exe") {
			text += "（通常表示在系统设置窗口里手动修改）"
		}
	}
	res.Evidence = []Evidence{{Kind: "process", Score: scoreProcess, Text: text}}
	return res
}

func short(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > 160 {
		return string(r[:160]) + "…"
	}
	return string(r)
}

// byCommand 处理系统代为写入的情况：写入前几秒内，有没有运行过提到这个名字的命令。
func (a *analyzer) byCommand(res *Result, c *model.Change, w *store.Write, cands []*candidate) *Result {
	if w == nil {
		return nil
	}
	name := strings.ToLower(strings.TrimPrefix(c.Key, `\`))
	if c.Category == model.Autostart {
		name = strings.ToLower(c.Current().Get("name"))
	}
	if len(name) < 4 {
		return nil
	}
	for i := len(a.in.Processes) - 1; i >= 0; i-- {
		p := &a.in.Processes[i]
		if p.Started.After(w.At) || w.At.Sub(p.Started) > 15*time.Second || a.isBroker(p.Image) {
			continue
		}
		if strings.Contains(strings.ToLower(p.Command), name) {
			res.Source, res.Group, res.Level, res.Score = model.WinBase(p.Image), "proc:"+p.GUID, Medium, scoreCommand
			res.Evidence = []Evidence{{Kind: "command", Score: scoreCommand,
				Text: fmt.Sprintf("由系统进程 %s 代为写入；几秒前刚运行过提到它的命令 %s", model.WinBase(w.Image), short(p.Command))}}
			// 执行命令的如果是某个软件自带的工具，就归给那个软件。
			for _, cd := range cands {
				if _, d := inside([]string{p.Image}, cd.dirs); d != "" {
					res.Source, res.Group = cd.name, cd.group
					break
				}
			}
			return res
		}
	}
	return nil
}

// WindowsSource 是系统自身变化的来源名称。
const WindowsSource = "Windows 系统"

func (a *analyzer) windows(res *Result, targets []string, signer string) *Result {
	// 第三方驱动送微软认证后，签名是“Microsoft Windows Hardware Compatibility Publisher”，不代表是系统自带的。
	if len(targets) == 0 || !strings.HasPrefix(signer, "Microsoft Windows") || strings.Contains(signer, "Hardware Compatibility") {
		return nil
	}
	for _, t := range targets {
		if !a.inWindows(t) {
			return nil
		}
	}
	res.Source, res.Group, res.Level, res.Score = WindowsSource, "windows", Medium, scorePath+scoreSigner
	res.Evidence = []Evidence{{Kind: "path", Score: res.Score, Text: "程序位于 Windows 目录，且由微软签名"}}
	return res
}

// software 描述软件自身的安装：来自哪个安装包，是不是被别的安装程序捆绑进来的。
func (a *analyzer) software(c *model.Change, cands []*candidate) *Result {
	res := &Result{Level: Medium, Evidence: []Evidence{{Kind: "registry", Text: "系统的已安装软件列表发生了变化"}}}
	var me *candidate
	for _, cd := range cands {
		if cd.recent && cd.key == c.Key && cd.snap == c.SnapID {
			me = cd
		}
	}
	if me == nil {
		return res
	}
	res.Source, res.Group = me.name, me.group
	if w := a.findWrite(c); w != nil {
		res.Exact = w.At
		if me.root != "" {
			res.Level = High
			res.Evidence = append(res.Evidence, Evidence{Kind: "process", Score: scoreProcess, Text: "日志显示安装程序是 " + me.rootImage})
			res.Origin = a.origin(me.rootImage)
		}
	}
	return res
}

// origin 说明安装程序是不是从下载目录运行的，以及从哪个网站下载。
func (a *analyzer) origin(image string) string {
	if image == "" {
		return ""
	}
	for _, d := range a.in.Downloads {
		if strings.EqualFold(d.Get("path"), image) {
			if h := d.Get("host"); h != "" {
				return fmt.Sprintf("下载的安装包 %s（来自 %s）", model.WinBase(image), h)
			}
			return "下载目录里的安装包 " + model.WinBase(image)
		}
	}
	return ""
}
