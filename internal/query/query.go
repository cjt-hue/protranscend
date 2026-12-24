package query

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/resolve"
	"github.com/cjt-hue/protranscend/internal/revert"
	"github.com/cjt-hue/protranscend/internal/store"
)

// DB 是回答问题所需的历史数据。
type DB struct {
	Now     time.Time
	First   time.Time // 从什么时候开始有记录
	State   model.State
	Changes []*model.Change // 全部变化，旧的在前
	Results map[int64]*attribute.Result
	Marks   []store.Mark // 用户的标记，用来划分改动的分组
}

// Load 读取全部历史。变化总量不大（通常每月几百到几千条），一次读完更简单。
func Load(s *store.Store, now time.Time) (*DB, error) {
	st, err := s.StateAt(now.Add(time.Second))
	if errors.Is(err, store.ErrNoData) {
		return nil, errors.New("还没有任何记录，请先运行 whodid snap 或 whodid install")
	}
	if err != nil {
		return nil, err
	}
	stats, err := s.Stats()
	if err != nil {
		return nil, err
	}
	cs, err := s.Changes(time.Time{})
	if err != nil {
		return nil, err
	}
	bodies, err := s.AttributionBodies(time.Time{})
	if err != nil {
		return nil, err
	}
	marks, err := s.Marks()
	if err != nil {
		return nil, err
	}
	db := &DB{Marks: marks, Now: now, First: stats.First, State: st, Changes: cs, Results: make(map[int64]*attribute.Result, len(bodies))}
	for id, b := range bodies {
		var r attribute.Result
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("读取来源判断 #%d: %w", id, err)
		}
		db.Results[id] = &r
	}
	return db, nil
}

// Entry 是一条变化及其来源，也是 --json 的输出单位。
type Entry struct {
	Change *model.Change     `json:"change"`
	Text   string            `json:"text"`
	Result *attribute.Result `json:"source,omitempty"`
}

func (d *DB) entry(c *model.Change) Entry { return Entry{c, Describe(c), d.Results[c.ID]} }

// program 是命令指向的程序。
type program struct {
	Path    string `json:"path"`
	Version string `json:"version,omitempty"`
	Scope   string `json:"scope,omitempty"`
	Alias   bool   `json:"alias,omitempty"`
}

func toProgram(m *resolve.Match) *program {
	if m == nil {
		return nil
	}
	return &program{m.Path(), m.Item.Get("version"), m.Entry.Scope, m.Item.Get("alias") != ""}
}

func (p *program) String() string {
	if p == nil {
		return "找不到这个命令"
	}
	s := p.Path
	if p.Version != "" {
		s += "（" + p.Version + "）"
	}
	if p.Alias {
		s += "（应用商店的占位程序，没安装时会打开商店）"
	}
	return s
}

// CmdStep 是命令指向的一次改变。
type CmdStep struct {
	Before *program `json:"before"`
	After  *program `json:"after"`
	Causes []Entry  `json:"causes"`
	Undo   string   `json:"undo,omitempty"` // 从现在的状态里只撤掉这些原因，命令会怎样
}

// CmdAnswer 是 whodid cmd 的结果。
type CmdAnswer struct {
	Name   string     `json:"name"`
	Now    *program   `json:"now"`
	Hidden []*program `json:"hidden,omitempty"` // 被排在前面的同名程序挡住
	Steps  []CmdStep  `json:"steps"`
	Stale  string     `json:"stale,omitempty"` // 当前终端实际会运行的程序，与新终端不同时才有
}

// Cmd 查一个命令为什么指向现在的程序。terminalPath 是当前终端的 PATH，可为空。
func (d *DB) Cmd(name, terminalPath string) CmdAnswer {
	a := CmdAnswer{Name: name}
	all := resolve.All(d.State, name)
	for i, m := range all {
		if i == 0 {
			a.Now = toProgram(m)
		} else {
			a.Hidden = append(a.Hidden, toProgram(m))
		}
	}
	for _, s := range resolve.History(d.State, d.Changes, name) {
		st := CmdStep{Before: toProgram(s.Before), After: toProgram(s.After)}
		causes := d.throughLinks(s.Changes)
		for _, c := range causes {
			st.Causes = append(st.Causes, d.entry(c))
		}
		if len(a.Steps) == 0 && s.Before != nil {
			st.Undo = d.without(causes, s.Changes, name, s.Before)
		}
		a.Steps = append(a.Steps, st)
	}
	if terminalPath != "" {
		// 用当前终端的 PATH 代替注册表里的 PATH 再查一次。
		st := model.State{model.PathExe: d.State[model.PathExe], model.Env: model.Items{}}
		for k, v := range d.State[model.Env] {
			if !strings.HasSuffix(k, `\PATH`) {
				st[model.Env][k] = v
			}
		}
		st[model.Env].Add(model.EnvKey(model.ScopeSystem, "PATH"), map[string]string{"value": terminalPath})
		if m := resolve.First(st, name); m != nil && !strings.EqualFold(m.Path(), a.Now.pathOrEmpty()) {
			a.Stale = m.Path()
		}
	}
	return a
}

func (p *program) pathOrEmpty() string {
	if p == nil {
		return ""
	}
	return p.Path
}

// throughLinks 把“链接指向的目录换了”造成的文件变化换成链接本身的变化，那才是真正改动的地方。
func (d *DB) throughLinks(causes []*model.Change) []*model.Change {
	var out []*model.Change
	seen := map[int64]bool{}
	for _, c := range causes {
		if c.Category == model.PathExe {
			for _, l := range d.Changes {
				if l.SnapID == c.SnapID && l.Category == model.Setting && strings.HasPrefix(l.Key, `link\`) && model.Within(c.Current().Get("path"), l.Current().Get("name")) {
					c = l
					break
				}
			}
		}
		if !seen[c.ID] {
			seen[c.ID] = true
			out = append(out, c)
		}
	}
	return out
}

// without 在内存里从现在的状态撤掉这几条原因，再查一次命令。能回到原来的程序，才说明它们确实是原因。
func (d *DB) without(causes, raw []*model.Change, name string, want *resolve.Match) string {
	st := model.State{model.Env: model.Items{}, model.PathExe: maps.Clone(d.State[model.PathExe])}
	for k, v := range d.State[model.Env] {
		st[model.Env][k] = v
	}
	// 之后别的软件加进去的内容要保留，所以和真正撤销时一样按条目处理。
	for i := len(raw) - 1; i >= 0; i-- {
		c := raw[i]
		p, err := revert.Rebase(c, st.Find(c.Category, c.Key), nil, nil)
		if err != nil {
			if !revert.Same(c.Category, st.Find(c.Category, c.Key), c.New) {
				return "这项之后又被改过，没有做撤掉后的验证"
			}
			p = c
		}
		if p.Old != nil && p != c && p.Category == model.Env { // 合并出来的 PATH 要重新展开变量
			it := *p.Old
			it.Attrs = map[string]string{"name": p.Old.Get("name"), "value": p.Old.Get("value"), "type": p.Old.Get("type")}
			if it.Get("type") != "REG_SZ" {
				it.Attrs["expanded"] = d.expandLike(it.Get("value"), c.Old, c.New, p.New)
			}
			p = &model.Change{Category: c.Category, Key: c.Key, Old: &it}
		}
		st.Revert(p)
	}
	// PATH 丢掉目录时，里面的命令也从记录里消失了（记为附带变化）。撤掉 PATH 的改动后它们会回来。
	snaps := map[int64]bool{}
	for _, c := range raw {
		if c.Category == model.Env {
			snaps[c.SnapID] = true
		}
	}
	for _, c := range d.Changes {
		if snaps[c.SnapID] && c.Category == model.PathExe && c.Derived() {
			st.Revert(c)
		}
	}
	got := resolve.First(st, name)
	switch {
	case got == nil:
		return "只撤掉这项改动，仍然找不到这个命令，说明还有别的原因"
	case strings.EqualFold(got.Path(), want.Path()):
		return "已在内存里验证：只撤掉这项改动，" + name + " 就会回到 " + got.Path()
	}
	return "只撤掉这项改动，" + name + " 会指向 " + got.Path() + "，不是原来的程序，说明还有别的改动在起作用"
}

// expandLike 展开合并后的 PATH：每一项的展开结果，从记录过的“原文 → 展开后”对应关系里取。
func (d *DB) expandLike(raw string, items ...*model.Item) string {
	m := map[string]string{}
	for _, it := range items {
		x, y := resolve.SplitPath(it.Get("value")), resolve.SplitPath(it.Get("expanded"))
		if len(x) == len(y) {
			for i := range x {
				m[x[i]] = y[i]
			}
		}
	}
	list := resolve.SplitPath(raw)
	for i, e := range list {
		if v := m[e]; v != "" {
			list[i] = v
		}
	}
	return strings.Join(list, ";")
}

type printer struct {
	strings.Builder
	now time.Time
}

func (p *printer) line(format string, args ...any) { fmt.Fprintf(p, format+"\n", args...) }

// source 输出来源、可信度和依据。
func (p *printer) source(r *attribute.Result, indent string) {
	if r == nil {
		p.line("%s来源：没有判断（变化发生时没有可用的线索）", indent)
		return
	}
	if ag := r.Agent; ag != nil && ag.Level != attribute.Unknown {
		p.line("%sAI 工具：%s（可信度：%s，%s）", indent, ag.Name, ag.Level.Label(), ag.Text)
		if ag.Command != "" {
			p.line("%s执行的命令：%s", indent, ag.Command)
		}
	}
	if r.Level == attribute.Unknown {
		p.line("%s来源：不确定", indent)
		if len(r.Maybe) > 0 {
			p.line("%s同一时期的安装：%s（只是时间接近，不能当成结论）", indent, strings.Join(r.Maybe, "、"))
		}
		return
	}
	p.line("%s来源：%s（可信度：%s）", indent, r.Source, r.Level.Label())
	if r.Origin != "" {
		p.line("%s安装包：%s", indent, r.Origin)
	}
	var ev []string
	for _, e := range r.Evidence {
		ev = append(ev, e.Text)
	}
	if len(ev) > 0 {
		p.line("%s依据：%s", indent, strings.Join(ev, "；"))
	}
}

// Text 返回给人看的版本。full 为 false 时只展开最近一次改变。
func (a CmdAnswer) Text(d *DB, full bool) string {
	p := &printer{now: d.Now}
	p.line("现在：%s → %s", a.Name, a.Now)
	if a.Stale != "" {
		p.line("注意：当前终端还在用旧的环境变量，这里运行的是 %s；重新打开终端后才会一致", a.Stale)
	}
	if len(a.Steps) == 0 {
		p.line("从 %s 开始记录以来，这个命令的指向没有变过", Clock(d.First, d.Now))
	}
	for i, s := range a.Steps {
		if i > 0 && !full {
			p.line("\n更早还有 %d 次改变，加 --all 查看", len(a.Steps)-1)
			break
		}
		if i > 0 {
			p.line("")
			p.line("那时：%s → %s", a.Name, s.After)
		}
		p.line("之前：%s → %s", a.Name, s.Before)
		for _, e := range s.Causes {
			p.line("时间：%s", When(e.Change, d.Now))
			p.line("原因：%s（编号 #%d）", e.Text, e.Change.ID)
			p.source(e.Result, "")
		}
		if s.Undo != "" {
			p.line("验证：%s", s.Undo)
		}
	}
	if len(a.Hidden) > 0 {
		p.line("\n另外还有 %d 个同名程序，因为排在后面而不会被用到：", len(a.Hidden))
		for _, h := range a.Hidden {
			p.line("  %s", h)
		}
	}
	return p.String()
}

// ExtAnswer 是 whodid ext 的结果。
type ExtAnswer struct {
	Ext   string  `json:"ext"`
	App   string  `json:"app"`
	Exe   string  `json:"exe,omitempty"`
	Steps []Entry `json:"steps"`
}

// Ext 查一种文件的默认打开方式是什么时候变的。
func (d *DB) Ext(ext string) (ExtAnswer, error) {
	ext = strings.ToLower(strings.TrimSpace(ext))
	if !strings.HasPrefix(ext, ".") && ext != "http" && ext != "https" && ext != "mailto" {
		ext = "." + ext
	}
	it := d.State.Find(model.Assoc, ext)
	a := ExtAnswer{Ext: ext, App: app(it), Exe: it.Get("exe")}
	for i := len(d.Changes) - 1; i >= 0; i-- {
		if c := d.Changes[i]; c.Category == model.Assoc && c.Key == ext {
			a.Steps = append(a.Steps, d.entry(c))
		}
	}
	if it == nil && len(a.Steps) == 0 {
		return a, fmt.Errorf("没有 %s 的记录：可能没有设置默认程序，或不在记录的类型之内", ext)
	}
	return a, nil
}

func (a ExtAnswer) Text(d *DB, full bool) string {
	p := &printer{now: d.Now}
	if a.App == "" {
		p.line("现在：%s 没有默认打开方式", a.Ext)
	} else {
		p.line("现在：%s 用 %s 打开", a.Ext, a.App)
	}
	if a.Exe != "" && a.Exe != a.App {
		p.line("程序：%s", a.Exe)
	}
	if len(a.Steps) == 0 {
		p.line("从 %s 开始记录以来没有变过", Clock(d.First, d.Now))
	}
	for i, e := range a.Steps {
		if i > 0 && !full {
			p.line("\n更早还有 %d 次改变，加 --all 查看", len(a.Steps)-1)
			break
		}
		p.line("\n时间：%s", When(e.Change, d.Now))
		p.line("改动：%s（编号 #%d）", e.Text, e.Change.ID)
		p.source(e.Result, "")
	}
	return p.String()
}

// ProcAnswer 说明一个程序属于谁、什么时候来的、靠什么自动启动。
type ProcAnswer struct {
	Path     string   `json:"path"`
	PIDs     []uint32 `json:"pids,omitempty"`
	Parent   string   `json:"parent,omitempty"`
	Services []string `json:"services,omitempty"`
	Owner    string   `json:"owner,omitempty"`
	Starts   []string `json:"starts,omitempty"`
	Install  *Entry   `json:"install,omitempty"` // 所属软件最近一次安装或更新
	Related  []Entry  `json:"related,omitempty"` // 让它自动启动的那条变化
	Unknown  string   `json:"unknown,omitempty"`
	windows  bool
}

// Proc 按进程名、进程号或路径查找。winDir 用来识别系统自带的程序。
func (d *DB) Proc(what string, running []model.Process, winDir string) ([]ProcAnswer, error) {
	want := strings.ToLower(strings.TrimSpace(what))
	pid, perr := strconv.ParseUint(want, 10, 32)
	byPID := map[uint32]model.Process{}
	for _, p := range running {
		byPID[p.PID] = p
	}
	groups := map[string]*ProcAnswer{}
	var order []string
	for _, p := range running {
		name := strings.ToLower(p.Name)
		if !(perr == nil && uint32(pid) == p.PID || perr != nil && (name == want || name == want+".exe" || strings.EqualFold(p.Path, want))) {
			continue
		}
		key := strings.ToLower(p.Path)
		if key == "" {
			key = name
		}
		g := groups[key]
		if g == nil {
			g = &ProcAnswer{Path: p.Path}
			if p.Path == "" {
				g.Path, g.Unknown = p.Name, "没有权限读取它的位置，可以换成管理员终端再试"
			}
			// 进程号会被重复使用：父进程必须比它更早启动才可信。
			if par, ok := byPID[p.Parent]; ok && !par.Started.IsZero() && par.Started.Before(p.Started) {
				g.Parent = par.Name
			}
			groups[key] = g
			order = append(order, key)
		}
		g.PIDs = append(g.PIDs, p.PID)
		g.Services = append(g.Services, p.Services...)
	}
	if len(groups) == 0 && perr != nil {
		// 没在运行：从记录里找提到它的自启项和服务。
		seen := map[string]bool{}
		for _, c := range []model.Category{model.Service, model.Driver, model.Autostart, model.Task, model.PathExe} {
			for _, it := range d.State[c] {
				for _, t := range attribute.Targets(&model.Change{Category: c, Key: it.Key, New: it}) {
					b := strings.ToLower(model.WinBase(t))
					if (b == want || b == want+".exe" || strings.EqualFold(t, want)) && !seen[strings.ToLower(t)] {
						seen[strings.ToLower(t)] = true
						groups[strings.ToLower(t)] = &ProcAnswer{Path: t}
						order = append(order, strings.ToLower(t))
					}
				}
			}
		}
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("没有找到 %s：它现在没在运行，记录里也没有提到它", what)
	}
	sort.Strings(order)
	var out []ProcAnswer
	for _, k := range order {
		g := groups[k]
		if g.Unknown == "" {
			d.fill(g, winDir)
		}
		out = append(out, *g)
	}
	return out, nil
}

func (d *DB) fill(g *ProcAnswer, winDir string) {
	g.windows = model.Within(g.Path, winDir)
	key, owner := d.owner(g.Path)
	if owner != nil {
		g.Owner = strings.TrimSpace(owner.Get("name") + " " + owner.Get("version"))
	}
	for i := len(d.Changes) - 1; i >= 0; i-- {
		if c := d.Changes[i]; owner != nil && c.Category == model.Software && c.Key == key && c.Kind != model.Removed {
			e := d.entry(c)
			g.Install = &e
			break
		}
	}
	for _, cat := range []model.Category{model.Service, model.Driver, model.Autostart, model.Task} {
		keys := make([]string, 0)
		for k, it := range d.State[cat] {
			for _, t := range attribute.Targets(&model.Change{Category: cat, Key: k, New: it}) {
				if strings.EqualFold(t, g.Path) {
					keys = append(keys, k)
					break
				}
			}
		}
		sort.Strings(keys)
		if g.windows && len(keys) > 5 { // 例如 svchost.exe 承载上百个服务
			g.Starts = append(g.Starts, fmt.Sprintf("%d 个%s", len(keys), cat.Label()))
			continue
		}
		for _, k := range keys {
			it := d.State[cat][k]
			s := cat.Label() + " " + it.Get("name")
			if v := it.Get("start"); v != "" {
				s += "（" + v + "）"
			}
			if it.Get("disabled") != "" {
				s += "（已禁用）"
			}
			g.Starts = append(g.Starts, s)
			for i := len(d.Changes) - 1; i >= 0; i-- {
				if c := d.Changes[i]; c.Category == cat && c.Key == k {
					g.Related = append(g.Related, d.entry(c))
					break
				}
			}
		}
	}
}

// owner 找出目录最具体的那个软件。
func (d *DB) owner(path string) (string, *model.Item) {
	bestLen, bestKey := 0, ""
	for k, it := range d.State[model.Software] {
		for _, dir := range attribute.InstallDirs(it) {
			if n := len(model.NormDir(dir)); model.Within(path, dir) && (n > bestLen || n == bestLen && k < bestKey) {
				bestLen, bestKey = n, k
			}
		}
	}
	return bestKey, d.State.Find(model.Software, bestKey)
}

// ProcText 输出一个或多个程序的说明。
func ProcText(d *DB, list []ProcAnswer) string {
	p := &printer{now: d.Now}
	for i, a := range list {
		if i > 0 {
			p.line("")
		}
		p.line("程序：%s", a.Path)
		if len(a.PIDs) > 0 {
			ids := make([]string, 0, 5)
			for _, n := range a.PIDs[:min(5, len(a.PIDs))] {
				ids = append(ids, fmt.Sprint(n))
			}
			more := ""
			if len(a.PIDs) > 5 {
				more = fmt.Sprintf(" 等 %d 个", len(a.PIDs))
			}
			p.line("状态：正在运行（进程号 %s%s）", strings.Join(ids, "、"), more)
		} else {
			p.line("状态：现在没有运行")
		}
		if a.Unknown != "" {
			p.line("说明：%s", a.Unknown)
			continue
		}
		if a.Parent != "" {
			p.line("由谁启动：%s", a.Parent)
		}
		if n := len(a.Services); n > 0 {
			p.line("承载的服务：%s", strings.Join(a.Services[:min(n, 12)], "、"))
		}
		switch {
		case a.Owner != "":
			p.line("所属软件：%s", a.Owner)
		case a.windows:
			p.line("所属软件：位于 Windows 目录，通常是系统自带")
		default:
			p.line("所属软件：没有对应的已安装软件，可能是免安装程序")
		}
		if a.Install != nil {
			p.line("记录：%s  %s", When(a.Install.Change, d.Now), a.Install.Text)
			if r := a.Install.Result; r != nil && r.Origin != "" {
				p.line("安装包：%s", r.Origin)
			}
		} else if a.Owner != "" {
			p.line("记录：在 %s 开始记录之前就已安装", Clock(d.First, d.Now))
		}
		if len(a.Starts) > 0 {
			p.line("自动启动：%s", strings.Join(a.Starts, "、"))
		} else if !a.windows {
			p.line("自动启动：没有发现自启项、服务或计划任务指向它")
		}
		for _, e := range a.Related {
			p.line("  %s  %s", When(e.Change, d.Now), e.Text)
			p.source(e.Result, "    ")
		}
	}
	return p.String()
}

// PortUse 是占用某个端口的一个程序。
type PortUse struct {
	Sockets []string     `json:"sockets"`
	PID     uint32       `json:"pid"`
	Program []ProcAnswer `json:"program,omitempty"`
	Note    string       `json:"note,omitempty"`
}

// Port 查谁占用了端口。
func (d *DB) Port(port uint16, socks []model.Socket, running []model.Process, winDir string) []PortUse {
	var out []PortUse
	idx := map[uint32]int{}
	for _, s := range socks {
		if s.Local.Port() != port {
			continue
		}
		i, ok := idx[s.PID]
		if !ok {
			i = len(out)
			idx[s.PID] = i
			u := PortUse{PID: s.PID}
			if s.PID == 4 {
				u.Note = "由 Windows 内核占用，通常是 IIS 等使用系统 HTTP 服务（http.sys）的程序，或文件共享"
			} else if list, err := d.Proc(fmt.Sprint(s.PID), running, winDir); err == nil {
				u.Program = list
			} else {
				u.Note = "占用它的程序刚刚退出"
			}
			out = append(out, u)
		}
		out[i].Sockets = append(out[i].Sockets, s.Proto+" "+s.Local.String())
	}
	return out
}

func PortText(d *DB, port uint16, uses []PortUse) string {
	p := &printer{now: d.Now}
	if len(uses) == 0 {
		p.line("端口 %d 现在没有被占用", port)
	}
	for i, u := range uses {
		if i > 0 {
			p.line("")
		}
		p.line("端口 %d 被进程 %d 占用（%s）", port, u.PID, strings.Join(u.Sockets, "、"))
		if u.Note != "" {
			p.line("说明：%s", u.Note)
		}
		p.WriteString(ProcText(d, u.Program))
	}
	return p.String()
}
