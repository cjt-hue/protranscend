// Package resolve 还原 Windows 在某一时刻查找命令的过程，并找出是哪次变化让结果不同。
//
// 规则与 cmd.exe 一致：依次查找系统 PATH、用户 PATH 的每个目录，
// 在同一目录内按 PATHEXT 的顺序尝试扩展名。当前目录、别名、doskey 宏和
// PowerShell 的函数不在范围内，因为它们不是持久的系统状态。
package resolve

import (
	"regexp"
	"strings"

	"github.com/cjt-hue/protranscend/internal/model"
)

const defaultPathExt = ".COM;.EXE;.BAT;.CMD;.VBS;.VBE;.JS;.JSE;.WSF;.WSH;.MSC"

var reVar = regexp.MustCompile(`%([^%;]+)%`)

// Expand 展开 %NAME%。和 Windows 一样，未定义的变量保持原样。
func Expand(s string, lookup func(string) (string, bool)) string {
	// 变量的值里还可能引用别的变量；限制层数以免互相引用时死循环。
	for range 5 {
		next := reVar.ReplaceAllStringFunc(s, func(m string) string {
			if v, ok := lookup(strings.ToUpper(m[1 : len(m)-1])); ok {
				return v
			}
			return m
		})
		if next == s {
			break
		}
		s = next
	}
	return s
}

// References 返回字符串里引用的变量名（大写）。
func References(s string) map[string]bool {
	out := map[string]bool{}
	for _, m := range reVar.FindAllStringSubmatch(s, -1) {
		out[strings.ToUpper(m[1])] = true
	}
	return out
}

// Entry 是 PATH 里的一个目录。
type Entry struct {
	Dir   string // 展开后的原始写法
	Scope string // 来自系统还是用户 PATH
}

// SplitPath 拆分 PATH，忽略空项。
func SplitPath(s string) []string {
	var out []string
	for _, d := range strings.Split(s, ";") {
		if d = strings.Trim(strings.TrimSpace(d), `"`); d != "" {
			out = append(out, d)
		}
	}
	return out
}

func value(it *model.Item) string {
	if v := it.Get("expanded"); v != "" {
		return v
	}
	return it.Get("value")
}

// PathEntries 返回新开的终端会用到的 PATH 目录，系统在前、用户在后。
func PathEntries(s model.State) []Entry {
	var out []Entry
	for _, scope := range []string{model.ScopeSystem, model.ScopeUser} {
		for _, d := range SplitPath(value(s.Find(model.Env, model.EnvKey(scope, "PATH")))) {
			out = append(out, Entry{Dir: d, Scope: scope})
		}
	}
	return out
}

func pathExts(s model.State) []string {
	v := value(s.Find(model.Env, model.EnvKey(model.ScopeUser, "PATHEXT")))
	if v == "" {
		v = value(s.Find(model.Env, model.EnvKey(model.ScopeSystem, "PATHEXT")))
	}
	if v == "" {
		v = defaultPathExt
	}
	var out []string
	for _, e := range strings.Split(strings.ToLower(v), ";") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}

// Match 是找到的一个候选程序。
type Match struct {
	Item  *model.Item
	Entry Entry
}

// Path 返回程序的完整路径。
func (m *Match) Path() string {
	if m == nil {
		return ""
	}
	return m.Item.Get("path")
}

func same(a, b *Match) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Item.Equal(b.Item)
}

// All 返回命令的全部候选，第一个就是实际会运行的程序，其余被它挡住。
func All(s model.State, name string) []*Match {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || strings.ContainsAny(name, `\/:`) {
		return nil
	}
	exts := pathExts(s)
	var names []string
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		names = append(names, name)
	}
	for _, e := range exts {
		names = append(names, name+e)
	}
	var out []*Match
	seen := map[string]bool{}
	for _, e := range PathEntries(s) {
		dir := model.NormDir(e.Dir)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		for _, n := range names {
			if it := s.Find(model.PathExe, ExeKey(dir, n)); it != nil {
				out = append(out, &Match{Item: it, Entry: e})
			}
		}
	}
	return out
}

// ExeKey 是命令文件在状态里的 Key。
func ExeKey(dir, name string) string {
	return strings.TrimSuffix(model.NormDir(dir), `\`) + `\` + strings.ToLower(name)
}

// First 返回实际会运行的程序，没有则为 nil。
func First(s model.State, name string) *Match {
	if all := All(s, name); len(all) > 0 {
		return all[0]
	}
	return nil
}

// Step 是命令指向的一次改变。
type Step struct {
	Before, After *Match
	Changes       []*model.Change // 造成改变的最小集合，主要原因在前
}

// relevant 判断一条变化是否可能影响该命令。
func relevant(c *model.Change, name string) bool {
	switch c.Category {
	case model.Env:
		n := c.Key[strings.IndexByte(c.Key, '\\')+1:]
		return n == "PATH" || n == "PATHEXT"
	case model.PathExe:
		base := model.WinBase(c.Key)
		return base == name || strings.HasPrefix(base, name+".")
	}
	return false
}

// History 从当前状态往回撤销变化，返回命令指向的每次改变，最近的在前。
// changes 必须按发生顺序排列（旧的在前）。
func History(current model.State, changes []*model.Change, name string) []Step {
	name = strings.ToLower(strings.TrimSpace(name))
	// 只保留与该命令有关的部分，避免反复复制几千个文件的状态。
	st := model.State{model.Env: model.Items{}, model.PathExe: model.Items{}}
	for k, v := range current[model.Env] {
		st[model.Env][k] = v
	}
	for k, v := range current[model.PathExe] {
		if b := model.WinBase(k); b == name || strings.HasPrefix(b, name+".") {
			st[model.PathExe][k] = v
		}
	}

	var steps []Step
	for end := len(changes); end > 0; {
		start := end - 1
		for start > 0 && changes[start-1].SnapID == changes[end-1].SnapID {
			start--
		}
		batch := changes[start:end]
		end = start

		var rel []*model.Change
		for _, c := range batch {
			if relevant(c, name) {
				rel = append(rel, c)
			}
		}
		if len(rel) == 0 {
			continue
		}
		after := First(st, name)
		for i := len(rel) - 1; i >= 0; i-- {
			st.Revert(rel[i])
		}
		before := First(st, name)
		if same(before, after) {
			continue
		}
		steps = append(steps, Step{Before: before, After: after, Changes: culprits(st, batch, rel, name, after)})
	}
	return steps
}

// culprits 用逐个剔除的办法求最小集合：去掉某条变化后结果仍然不变，说明它与此无关。
func culprits(before model.State, batch, rel []*model.Change, name string, want *Match) []*model.Change {
	keep := append([]*model.Change(nil), rel...)
	try := func(set []*model.Change) bool {
		st := before.Clone()
		for _, c := range set {
			st.Apply(c)
		}
		return same(First(st, name), want)
	}
	// 先尝试剔除文件变化，再尝试剔除环境变量变化；这样结果更偏向保留根本原因。
	for _, cat := range []model.Category{model.PathExe, model.Env} {
		for i := 0; i < len(keep); {
			if keep[i].Category != cat {
				i++
				continue
			}
			without := append(append([]*model.Change(nil), keep[:i]...), keep[i+1:]...)
			if try(without) {
				keep = without
			} else {
				i++
			}
		}
	}

	// PATH 引用的变量（例如 JAVA_HOME）和 PATH 自己都可能在这次改变，要分清是谁造成的。
	var env, files []*model.Change
	for i, c := range keep {
		if c.Category != model.Env {
			if !c.Derived() {
				files = append(files, c)
			}
			continue
		}
		refs := referenced(c, batch)
		alone := func(it, other *model.Item) bool { // 只让其中一方改变，看结果是否相同
			only := *c
			only.New = withVars(it, other, refs)
			set := append([]*model.Change(nil), keep...)
			set[i] = &only
			return try(set)
		}
		switch {
		case len(refs) == 0:
			env = append(env, c)
		case c.Old.Get("value") == c.New.Get("value"):
			env = append(env, refs...)
		case alone(c.New, c.Old):
			env = append(env, c)
		case alone(c.Old, c.New):
			env = append(env, refs...)
		default:
			env = append(append(env, refs...), c)
		}
	}
	if out := append(env, files...); len(out) > 0 {
		return out
	}
	return keep
}

// indirect 返回原文没变、只是展开结果变了的变量所引用的那些变化。
func indirect(c *model.Change, batch []*model.Change) []*model.Change {
	if c.Old.Get("value") != c.New.Get("value") {
		return nil
	}
	return referenced(c, batch)
}

// referenced 返回同一批里被 c 引用的环境变量变化。
func referenced(c *model.Change, batch []*model.Change) []*model.Change {
	if c.Kind != model.Modified {
		return nil
	}
	refs := References(c.Old.Get("value") + ";" + c.New.Get("value"))
	var out []*model.Change
	for _, o := range batch {
		if o != c && o.Category == model.Env && refs[varName(o)] {
			out = append(out, o)
		}
	}
	return out
}

func varName(c *model.Change) string { return c.Key[strings.IndexByte(c.Key, '\\')+1:] }

// withVars 保留 it 的原文，但引用了 refs 的目录改用另一方（变化前或变化后）的展开结果。
// 多数变量只保存了指纹，不知道原值，所以从 other 里相同写法的目录取展开结果。
func withVars(it, other *model.Item, refs []*model.Change) *model.Item {
	expansions := func(it *model.Item) ([]string, map[string]string) {
		raw, full := SplitPath(it.Get("value")), SplitPath(value(it))
		m := map[string]string{}
		if len(raw) == len(full) { // 变量的值里含有分号时对不上，只能放弃
			for i, d := range raw {
				m[d] = full[i]
			}
		}
		return raw, m
	}
	dirs, own := expansions(it)
	_, theirs := expansions(other)
	for i, d := range dirs {
		src := own
		for _, r := range refs {
			if References(d)[varName(r)] {
				src = theirs
			}
		}
		if v, ok := src[d]; ok {
			dirs[i] = v
		} else if v, ok := own[d]; ok {
			dirs[i] = v
		}
	}
	return &model.Item{Key: it.Key, Attrs: map[string]string{"value": it.Get("value"), "expanded": strings.Join(dirs, ";")}}
}

// PathDelta 比较两个 PATH，返回新增、删除的目录，以及共同目录的相对顺序是否改变。
func PathDelta(oldV, newV string) (added, removed []string, reordered bool) {
	o, n := SplitPath(oldV), SplitPath(newV)
	inOld, inNew := map[string]bool{}, map[string]bool{}
	for _, d := range o {
		inOld[model.NormDir(d)] = true
	}
	for _, d := range n {
		inNew[model.NormDir(d)] = true
	}
	var co, cn []string
	for _, d := range o {
		if k := model.NormDir(d); inNew[k] {
			co = append(co, k)
		} else {
			removed = append(removed, d)
		}
	}
	for _, d := range n {
		if k := model.NormDir(d); inOld[k] {
			cn = append(cn, k)
		} else {
			added = append(added, d)
		}
	}
	co, cn = uniq(co), uniq(cn)
	for i := range co {
		if co[i] != cn[i] {
			reordered = true
			break
		}
	}
	return added, removed, reordered
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// MarkDerived 标出只因 PATH 增减目录才出现或消失的命令文件，以及只因变量引用而变化的 PATH。
func MarkDerived(before, after model.State, changes []*model.Change) {
	dirs := func(s model.State) map[string]bool {
		m := map[string]bool{}
		for _, e := range PathEntries(s) {
			m[model.NormDir(e.Dir)] = true
		}
		return m
	}
	was, is := dirs(before), dirs(after)
	mark := func(c *model.Change) {
		if c.Extra == nil {
			c.Extra = map[string]string{}
		}
		c.Extra["derived"] = "1"
	}
	for _, c := range changes {
		switch c.Category {
		case model.PathExe:
			dir := model.NormDir(model.WinDir(c.Key))
			if was[dir] != is[dir] {
				mark(c)
			}
		case model.Env:
			if len(indirect(c, changes)) > 0 {
				mark(c)
			}
		}
	}
}
