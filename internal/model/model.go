// Package model 定义采集、对比、存储和倒查共用的数据结构。
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Category 是一类被记录的系统状态。
type Category string

const (
	Software  Category = "software"  // 已安装的软件
	Env       Category = "env"       // 环境变量
	PathExe   Category = "pathexe"   // PATH 各目录下的可执行文件
	Autostart Category = "autostart" // 开机自启项
	Service   Category = "service"   // 后台服务
	Driver    Category = "driver"    // 驱动
	Task      Category = "task"      // 计划任务
	Assoc     Category = "assoc"     // 文件默认打开方式
	Download  Category = "download"  // 下载目录里的安装包
	Setting   Category = "setting"   // 系统代理、DNS、hosts、脚本执行策略
	Security  Category = "security"  // 防火墙规则、杀毒排除项、UAC
	Package   Category = "package"   // npm、pip 等全局包和编辑器扩展
	Config    Category = "config"    // 常用工具的配置文件
)

// AllCategories 决定展示顺序。
var AllCategories = []Category{Software, Package, Env, Setting, Config, Autostart, Service, Driver, Task, Security, Assoc, PathExe, Download}

var labels = map[Category]string{
	Software: "软件", Env: "环境变量", PathExe: "命令文件", Autostart: "开机自启", Service: "后台服务",
	Driver: "驱动", Task: "计划任务", Assoc: "默认打开方式", Download: "下载",
	Setting: "系统设置", Security: "安全设置", Package: "全局包", Config: "配置文件",
}

// Label 返回类别的中文名。
func (c Category) Label() string { return labels[c] }

// Item 是某一类状态里的一个对象，例如一个服务。Key 在同一类别内唯一，且不区分大小写的部分已统一为小写。
type Item struct {
	Key   string            `json:"k"`
	Attrs map[string]string `json:"a"`
}

// Get 读取属性；对 nil 安全。
func (i *Item) Get(name string) string {
	if i == nil {
		return ""
	}
	return i.Attrs[name]
}

// Equal 比较两个对象的全部属性。
func (i *Item) Equal(o *Item) bool {
	if i == nil || o == nil {
		return i == o
	}
	if i.Key != o.Key || len(i.Attrs) != len(o.Attrs) {
		return false
	}
	for k, v := range i.Attrs {
		if w, ok := o.Attrs[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// Items 是一类状态的全部对象，以 Key 为索引。
type Items map[string]*Item

// Add 加入一个对象。值为空的属性不保存，避免“没有”和“空字符串”被当成变化。
func (m Items) Add(key string, attrs map[string]string) {
	for k, v := range attrs {
		if v == "" {
			delete(attrs, k)
		}
	}
	m[key] = &Item{Key: key, Attrs: attrs}
}

// Hash 计算与遍历顺序无关的摘要，用来快速判断一类状态有没有变化。
func (m Items) Hash() string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		it := m[k]
		names := make([]string, 0, len(it.Attrs))
		for n := range it.Attrs {
			names = append(names, n)
		}
		sort.Strings(names)
		fmt.Fprintf(h, "%d:%s%d;", len(k), k, len(names))
		for _, n := range names {
			fmt.Fprintf(h, "%d:%s%d:%s", len(n), n, len(it.Attrs[n]), it.Attrs[n])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// State 是某一时刻的完整状态。
type State map[Category]Items

// Clone 复制两层 map。Item 视为不可变，因此共享指针。
func (s State) Clone() State {
	out := make(State, len(s))
	for c, items := range s {
		m := make(Items, len(items))
		for k, v := range items {
			m[k] = v
		}
		out[c] = m
	}
	return out
}

// Find 查找一个对象，不存在时返回 nil。
func (s State) Find(c Category, key string) *Item { return s[c][key] }

// Kind 是变化的种类。
type Kind string

const (
	Added    Kind = "added"
	Removed  Kind = "removed"
	Modified Kind = "modified"
)

// Change 是一条变化。真实发生时间在 (After, At] 之间；
// 如果系统日志里找到了对应写入，Exact 是精确时间。
type Change struct {
	ID       int64             `json:"id"`
	SnapID   int64             `json:"snap"`
	After    time.Time         `json:"after"`
	At       time.Time         `json:"at"`
	Exact    time.Time         `json:"exact,omitzero"`
	Category Category          `json:"category"`
	Key      string            `json:"key"`
	Kind     Kind              `json:"kind"`
	Old      *Item             `json:"old,omitempty"`
	New      *Item             `json:"new,omitempty"`
	Extra    map[string]string `json:"extra,omitempty"` // 例如 signer；derived=1 表示由 PATH 增减目录带来的
}

// Derived 表示这条变化只是另一条变化的附带结果，默认不单独展示。
func (c *Change) Derived() bool { return c.Extra["derived"] != "" }

// Current 返回最能代表这条变化的对象：有新值用新值，否则用旧值。
func (c *Change) Current() *Item {
	if c.New != nil {
		return c.New
	}
	return c.Old
}

// When 返回用于展示的时间。
func (c *Change) When() time.Time {
	if !c.Exact.IsZero() {
		return c.Exact
	}
	return c.At
}

// Apply 把变化正向作用到状态上。
func (s State) Apply(c *Change) { s.set(c.Category, c.Key, c.New) }

// Revert 撤销一条变化。
func (s State) Revert(c *Change) { s.set(c.Category, c.Key, c.Old) }

func (s State) set(cat Category, key string, it *Item) {
	if s[cat] == nil {
		s[cat] = Items{}
	}
	if it == nil {
		delete(s[cat], key)
	} else {
		s[cat][key] = it
	}
}

// Diff 对比一类状态的前后两次结果，按 Key 排序返回变化。
func Diff(cat Category, before, after Items) []*Change {
	var out []*Change
	for k, n := range after {
		o := before[k]
		switch {
		case o == nil:
			out = append(out, &Change{Category: cat, Key: k, Kind: Added, New: n})
		case !o.Equal(n) && !(cat == Assoc && sameAssoc(o, n)):
			out = append(out, &Change{Category: cat, Key: k, Kind: Modified, Old: o, New: n})
		}
	}
	for k, o := range before {
		if after[k] == nil {
			out = append(out, &Change{Category: cat, Key: k, Kind: Removed, Old: o})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// sameAssoc 忽略只有显示名称不同的打开方式：Windows 有时过一会儿才读得出名称，并不是谁改了。
func sameAssoc(a, b *Item) bool {
	for _, k := range []string{"exe", "progid", "class", "choice"} {
		if a.Get(k) != b.Get(k) {
			return false
		}
	}
	return a.Get("exe") != ""
}

// 环境变量的 Key：作用范围加大写变量名。
func EnvKey(scope, name string) string { return scope + `\` + strings.ToUpper(name) }

const (
	ScopeSystem = "system"
	ScopeUser   = "user"
)

// NormDir 统一目录写法，便于比较：去引号、统一分隔符、去掉结尾的反斜杠、转小写。
func NormDir(p string) string {
	p = strings.ToLower(strings.ReplaceAll(strings.Trim(strings.TrimSpace(p), `"`), "/", `\`))
	for len(p) > 3 && strings.HasSuffix(p, `\`) {
		p = p[:len(p)-1]
	}
	if len(p) == 3 && strings.HasSuffix(p, `:\`) {
		return p
	}
	return strings.TrimSuffix(p, `\`)
}

// Within 判断 path 是否就是 dir 或位于 dir 之内。过短的目录（盘符、空）一律返回 false，
// 否则任何文件都会“属于”装在盘符根目录下的软件。
func Within(path, dir string) bool {
	path, dir = NormDir(path), NormDir(dir)
	if len(dir) <= 3 {
		return false
	}
	return path == dir || strings.HasPrefix(path, dir+`\`)
}

// WinBase 返回 Windows 路径的文件名部分，可在任何系统上使用。
func WinBase(p string) string { return p[strings.LastIndexAny(p, `\/`)+1:] }

// WinDir 返回 Windows 路径的目录部分。
func WinDir(p string) string {
	if i := strings.LastIndexAny(p, `\/`); i >= 0 {
		return p[:i]
	}
	return ""
}

// WinAbs 判断是不是带盘符或网络位置的完整路径。
func WinAbs(p string) bool {
	return len(p) > 2 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') || strings.HasPrefix(p, `\\`)
}
