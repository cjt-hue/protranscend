// Package health 做体检：从 Windows 自己的日志里找出以前报过的错误，并检查现在的环境有没有问题。
//
// Windows 平时就会记录程序崩溃、蓝屏、服务失败等，所以安装本工具之前的错误也查得到，
// 只要日志还没有因为写满而被覆盖。
package health

import (
	"encoding/xml"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/redact"
)

// Event 是一条 Windows 日志。
type Event struct {
	Provider string
	ID       int
	Level    int // 1 严重，2 错误，3 警告，4 信息
	At       time.Time
	Data     []string // 按顺序排列；不同 Windows 版本里有的有名称，有的没有，但顺序一致
	Named    map[string]string
}

func (e Event) at(i int) string {
	if i < len(e.Data) {
		return strings.TrimSpace(e.Data[i])
	}
	return ""
}

// ParseEvent 解析日志的 XML。
func ParseEvent(text string) (Event, error) {
	type data struct {
		Name  string `xml:"Name,attr"`
		Value string `xml:",chardata"`
	}
	var raw struct {
		System struct {
			Provider struct {
				Name string `xml:"Name,attr"`
			}
			EventID     int
			Level       int
			TimeCreated struct {
				SystemTime time.Time `xml:"SystemTime,attr"`
			}
		}
		Data []data `xml:"EventData>Data"`
		User struct {
			Any []struct {
				Fields []struct {
					XMLName xml.Name
					Value   string `xml:",chardata"`
				} `xml:",any"`
			} `xml:",any"`
		} `xml:"UserData"`
	}
	if err := xml.Unmarshal([]byte(text), &raw); err != nil {
		return Event{}, err
	}
	e := Event{Provider: raw.System.Provider.Name, ID: raw.System.EventID, Level: raw.System.Level, At: raw.System.TimeCreated.SystemTime, Named: map[string]string{}}
	for _, d := range raw.Data {
		e.Data = append(e.Data, d.Value)
		if d.Name != "" {
			e.Named[d.Name] = d.Value
		}
	}
	for _, a := range raw.User.Any {
		for _, f := range a.Fields {
			e.Data = append(e.Data, f.Value)
			e.Named[f.XMLName.Local] = f.Value
		}
	}
	return e, nil
}

// Severity 是一个问题的轻重。
type Severity int

const (
	Ignore  Severity = iota // 常见的无害记录
	Notice                  // 值得留意
	Serious                 // 应当处理
)

func (s Severity) Label() string {
	return [...]string{"通常可以忽略", "值得留意", "应当处理"}[s]
}

func (s Severity) MarshalText() ([]byte, error) {
	return []byte([...]string{"ignore", "notice", "serious"}[s]), nil
}

// Problem 是反复出现的同一个错误。
type Problem struct {
	Title    string    `json:"title"`
	Meaning  string    `json:"meaning,omitempty"`
	Severity Severity  `json:"severity"`
	Count    int       `json:"count"`
	First    time.Time `json:"first"`
	Last     time.Time `json:"last"`
	Detail   string    `json:"detail,omitempty"` // 最近一次的具体信息
	Software string    `json:"software,omitempty"`
	Fixed    bool      `json:"fixed,omitempty"` // 后来已经成功
	Unclear  bool      `json:"unclear,omitempty"`
	Links    []Link    `json:"links,omitempty"`

	key   string
	paths []string // 涉及的文件，用来找对应的软件
	names []string
}

// Link 是可能与错误有关的一次改动。
type Link struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	Why  string    `json:"why"`
	Same bool      `json:"same"` // 涉及同一个软件；否则只是时间接近
}

// Install 是一次软件、更新或驱动的安装，来自 Windows 日志、注册表或本工具的记录。
type Install struct {
	At     time.Time
	Day    bool // 只知道是哪一天
	Text   string
	Name   string
	Dirs   []string
	Known  bool // 来自本工具的记录
	Kernel bool // 系统目录里的驱动，只可能和蓝屏、硬件问题有关
}

var codes = map[string]string{
	"c0000005": "程序访问了不该访问的内存，多是程序自身、插件或驱动的缺陷",
	"c0000135": "缺少需要的 DLL 文件，常见原因是运行库没有安装或被卸载",
	"c0000139": "DLL 版本不对，找不到需要的函数，常见原因是 PATH 里有另一个同名的 DLL",
	"c000007b": "32 位和 64 位的文件混在了一起，或文件已损坏",
	"c0000142": "DLL 初始化失败",
	"c0000409": "程序发现内部状态异常后主动中止",
	"c0000374": "程序的内存数据被破坏",
	"c00000fd": "调用层数太深，栈空间用完",
	"c000001d": "处理器不支持程序用到的指令，或文件已损坏",
	"c0000006": "读取程序文件失败，可能是硬盘、U 盘或网络盘出了问题",
	"c06d007e": "找不到需要的 DLL 文件",
	"c06d007f": "DLL 里找不到需要的函数，版本不匹配",
	"e0434352": ".NET 程序出现没有处理的错误",
	"e06d7363": "C++ 程序出现没有处理的错误",
	"80131623": ".NET 程序遇到无法继续的错误，主动中止",
	"80131506": ".NET 运行时内部出错",
	"40000015": "程序主动中止",
	"80000003": "程序遇到断点或内部检查失败",
}

var stops = map[string]string{
	"1a": "内存管理出错，可能是内存条或驱动", "3b": "系统服务出错，多由驱动引起", "50": "访问了不存在的内存，可能是驱动或内存条", "7a": "从硬盘读取系统数据失败",
	"7e": "驱动出现没有处理的错误", "9f": "驱动没有正确处理睡眠或唤醒", "a": "驱动访问了错误的内存", "c2": "驱动错误地使用内存", "d1": "驱动访问了错误的内存，常见于网卡和显卡驱动",
	"ef": "关键的系统进程意外退出", "116": "显卡没有响应，恢复失败", "117": "显卡没有响应", "119": "显卡调度出错", "124": "硬件报告了严重错误，例如处理器、内存或供电", "133": "驱动占用处理器太久",
	"139": "系统内部数据被破坏，多由驱动引起", "154": "硬盘读取出错", "1e": "驱动或系统出现没有处理的错误", "c000021a": "关键的系统进程意外退出", "e2": "由用户或软件主动触发的蓝屏",
}

var winErrors = map[string]string{
	"2": "找不到文件", "3": "找不到路径", "5": "拒绝访问", "31": "设备没有正常工作", "1053": "没有及时响应启动请求", "1056": "已经在运行", "1058": "服务被禁用", "1060": "服务不存在", "1067": "进程意外终止",
	"1068": "它依赖的服务没有启动", "1069": "登录失败，通常是账户密码变了", "1075": "它依赖的服务不存在", "1077": "从未启动过", "126": "找不到 DLL", "127": "DLL 里找不到函数", "193": "不是有效的程序文件", "577": "驱动签名无效", "1275": "驱动被系统阻止加载",
}

var reCode = regexp.MustCompile(`%%(\d+)`)

func winError(s string) string {
	m := reCode.FindStringSubmatch(s)
	if m == nil {
		return strings.TrimSpace(s)
	}
	if t := winErrors[m[1]]; t != "" {
		return t
	}
	if n, _ := strconv.ParseInt(m[1], 10, 64); n > 0x7fffffff {
		return fmt.Sprintf("错误代码 0x%x", n)
	}
	return "错误代码 " + m[1]
}

func code(s string) string {
	return strings.TrimLeft(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "0x"), "0")
}

func oneLine(s string) string {
	s = redact.Command(strings.Join(strings.Fields(s), " "))
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}

// classify 把一条日志翻译成问题；不是错误时 ok 为 false。
func classify(e Event) (p Problem, ok bool) {
	p = Problem{Severity: Notice}
	set := func(key, title string) { p.key, p.Title = key, title }
	switch e.Provider {
	case "Application Error":
		app, module, c := e.at(0), e.at(3), code(e.at(6))
		if e.ID != 1000 || app == "" {
			return p, false
		}
		if len(c) == 7 { // 前面的 0 被去掉了
			c = "0" + c
		}
		set("crash\\"+strings.ToLower(app+"\\"+module)+"\\"+c, app+" 崩溃")
		p.names, p.paths = []string{app}, []string{e.at(10), e.at(11)}
		p.Meaning = codes[c]
		if p.Meaning == "" && c != "" {
			p.Meaning = "异常代码 0x" + c
		}
		p.Detail = "版本 " + e.at(1)
		if module != "" && !strings.EqualFold(module, app) && !strings.EqualFold(module, "unknown") {
			p.Detail += "，出错的模块 " + module
			if m := e.at(11); m != "" {
				p.Detail += "（" + m + "）"
			}
		}
	case "Application Hang":
		if e.at(0) == "" {
			return p, false
		}
		set("hang\\"+strings.ToLower(e.at(0)), e.at(0)+" 没有响应，被关闭")
		p.names, p.paths, p.Detail = []string{e.at(0)}, []string{e.at(5)}, "版本 "+e.at(1)
	case ".NET Runtime":
		app, info := netCrash(e.at(0))
		if e.ID != 1026 || app == "" {
			return p, false
		}
		kind, _, _ := strings.Cut(info, ":")
		set("net\\"+strings.ToLower(app+"\\"+kind), app+" 崩溃")
		p.names, p.Meaning, p.Detail = []string{app}, codes["e0434352"], oneLine(info)
	case "SideBySide":
		all := strings.Join(e.Data, " ")
		what := "需要的运行库"
		if m := reAssembly.FindString(all); m != "" {
			what = "运行库 " + m
		}
		app := ""
		for _, d := range e.Data {
			if s := strings.ToLower(d); strings.HasSuffix(s, ".exe") || strings.HasSuffix(s, ".dll") || strings.HasSuffix(s, ".manifest") {
				app = strings.TrimSuffix(d, ".Manifest")
				break
			}
		}
		if app == "" {
			set("sxs\\"+strings.ToLower(what), "有程序因为缺少"+what+"无法启动")
		} else {
			set("sxs\\"+strings.ToLower(app), model.WinBase(app)+" 无法启动，缺少"+what)
			p.names, p.paths = []string{model.WinBase(app)}, []string{app}
		}
		p.Meaning = "多数情况安装对应版本的 Visual C++ 运行库可以解决"
	case "Application Popup":
		text := oneLine(e.at(1))
		if text == "" {
			return p, false
		}
		title := oneLine(e.at(0))
		set("popup\\"+strings.ToLower(title), "弹出过错误窗口："+title)
		p.Detail = text
		if m := reDLL.FindString(e.at(1)); m != "" {
			p.key += "\\" + strings.ToLower(m)
		}
		app, _, _ := strings.Cut(title, " - ")
		p.names = []string{app}
	case "MsiInstaller":
		if e.ID == 1033 && e.at(3) != "0" && e.at(3) != "3010" && e.at(3) != "1641" && e.at(3) != "1602" && e.at(0) != "" { // 1602 是用户取消
			set("msi\\"+strings.ToLower(e.at(0)), "安装 "+e.at(0)+" 失败")
			p.Meaning, p.names = "Windows Installer 错误 "+e.at(3), []string{e.at(0)}
		} else {
			return p, false
		}
	case "Microsoft-Windows-WindowsUpdateClient":
		if e.ID != 20 {
			return p, false
		}
		t := first(e.Named["updateTitle"], e.at(1))
		set("update\\"+strings.ToLower(t), "系统更新失败："+t)
		p.Meaning = "错误代码 " + first(e.Named["errorCode"], e.at(0))
	case "Microsoft-Windows-WER-SystemErrorReporting":
		stop, _, _ := strings.Cut(e.at(0), " ")
		c := code(stop)
		set("bsod\\"+c, "蓝屏，代码 0x"+strings.ToUpper(c))
		p.Severity, p.Meaning, p.Detail = Serious, stops[c], e.at(0)
	case "Microsoft-Windows-Kernel-Power":
		if e.ID != 41 {
			return p, false
		}
		if b := e.Named["BugcheckCode"]; b != "" && b != "0" {
			n, _ := strconv.ParseInt(b, 10, 64)
			c := strconv.FormatInt(n, 16)
			set("bsod\\"+c, "蓝屏，代码 0x"+strings.ToUpper(c))
			p.Severity, p.Meaning = Serious, stops[c]
			break
		}
		set("power", "电脑没有正常关机就重启了")
		p.Severity, p.Meaning = Serious, "可能是断电、死机后强制关机，或供电、过热问题。日志里没有蓝屏记录"
		if b := e.Named["PowerButtonTimestamp"]; b != "" && b != "0" {
			set("powerbutton", "长按电源键强制关机")
			p.Severity, p.Meaning = Notice, "通常是因为当时电脑卡死"
		}
	case "EventLog":
		if e.ID != 6008 {
			return p, false
		}
		set("power", "电脑没有正常关机就重启了")
		p.Severity, p.Meaning = Serious, "可能是断电、死机后强制关机，或供电、过热问题。日志里没有蓝屏记录"
	case "Service Control Manager":
		name := e.at(0)
		why := ""
		switch e.ID {
		case 7000:
			why = winError(e.at(1))
		case 7001:
			why = "它依赖的 " + e.at(1) + " 没有启动：" + winError(e.at(2))
		case 7009, 7011:
			name, why = e.at(1), "等待超时，电脑当时可能很忙"
		case 7023, 7024:
			why = winError(e.at(1))
		case 7026:
			why, name = "开机时没有加载："+oneLine(e.at(0)), "部分驱动"
		case 7031, 7034:
			set("svc\\"+strings.ToLower(name), "服务 "+name+" 意外停止")
			p.Meaning = "它的程序崩溃或被结束"
		default:
			return p, false
		}
		if p.key == "" {
			set("svc\\"+strings.ToLower(name), "服务 "+name+" 启动失败")
			p.Meaning = why
		}
		p.names = []string{name}
	case "disk", "Disk":
		switch e.ID {
		case 7, 51, 52, 154:
			p.Severity, p.Meaning = Serious, map[int]string{7: "硬盘有坏块", 51: "读写硬盘时出错", 52: "硬盘预告即将损坏", 154: "硬盘读写失败"}[e.ID]+"。请先备份重要文件，再检查硬盘"
		case 11, 153:
			p.Meaning = "读写曾经失败后重试，可能是数据线、接口、U 盘或硬盘的问题"
		default:
			return p, false
		}
		set("disk\\"+strconv.Itoa(e.ID)+e.at(0), "硬盘出错（"+e.at(0)+"）")
	case "Ntfs", "Microsoft-Windows-Ntfs":
		if e.ID != 55 && e.ID != 98 || e.Level > 2 {
			return p, false
		}
		set("ntfs", "硬盘上的文件系统损坏")
		p.Severity, p.Meaning = Serious, "请备份后在“此电脑”里对该盘执行查错"
	case "Microsoft-Windows-WHEA-Logger":
		set("whea\\"+strconv.Itoa(e.ID), "硬件报告了错误")
		p.Meaning = "处理器、内存或扩展设备的错误"
		if e.Level <= 2 {
			p.Severity = Serious
		} else {
			p.Meaning += "，已自动纠正"
		}
	case "Display":
		if e.ID != 4101 {
			return p, false
		}
		set("display\\"+e.at(0), "显卡驱动停止响应后恢复（"+e.at(0)+"）")
		p.Meaning = "屏幕会短暂黑一下。常见原因是显卡驱动、超频或过热"
	case "Microsoft-Windows-Kernel-PnP":
		if e.ID != 219 {
			return p, false
		}
		n := first(e.Named["DriverName"], e.at(1))
		set("pnp\\"+strings.ToLower(n), "有设备的驱动加载失败："+n)
	case "Microsoft-Windows-DistributedCOM", "DCOM":
		set("dcom", "系统组件的权限提示（DistributedCOM）")
		p.Severity, p.Meaning = Ignore, "微软说明过，这类记录不影响使用"
	case "WER": // 由本包从错误报告文件生成
		set("wer\\"+strings.ToLower(e.at(0)+e.at(1)), e.at(1)+" 出过错（"+e.at(0)+"）")
		p.names, p.paths = []string{e.at(1)}, []string{e.at(2)}
		p.Meaning = "来自 Windows 保存的错误报告"
	default:
		if e.Level == 0 || e.Level > 2 {
			return p, false
		}
		set(fmt.Sprintf("other\\%s\\%d", e.Provider, e.ID), fmt.Sprintf("%s 记录了错误（事件 %d）", e.Provider, e.ID))
		p.Severity, p.Unclear, p.Detail = Ignore, true, oneLine(strings.Join(e.Data, "，"))
	}
	return p, true
}

var (
	reAssembly = regexp.MustCompile(`Microsoft\.(VC\d+|Windows)\.[\w.-]+`)
	reDLL      = regexp.MustCompile(`(?i)[\w.+-]+\.dll`)
	reNetApp   = regexp.MustCompile(`(?m)^(?:Application|应用程序)\s*[:：]\s*(.+?)\s*$`)
	reNetInfo  = regexp.MustCompile(`(?m)^(?:Exception Info|异常信息|Description|说明)\s*[:：]\s*(.+?)\s*$`)
)

func netCrash(s string) (app, info string) {
	if m := reNetApp.FindStringSubmatch(s); m != nil {
		app = m[1]
	}
	for _, m := range reNetInfo.FindAllStringSubmatch(s, -1) {
		info = m[1] // “异常信息”在“说明”之后，更具体
	}
	return app, info
}

func first(list ...string) string {
	for _, s := range list {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

// Installs 从日志里找出安装过的软件、更新、服务和驱动。
func Installs(events []Event) []Install {
	var out []Install
	for _, e := range events {
		switch {
		case e.Provider == "MsiInstaller" && e.ID == 1033 && (e.at(3) == "0" || e.at(3) == "3010"):
			out = append(out, Install{At: e.At, Text: "安装 " + e.at(0) + " " + e.at(1), Name: e.at(0)})
		case e.Provider == "MsiInstaller" && e.ID == 1034 && e.at(3) == "0":
			out = append(out, Install{At: e.At, Text: "卸载 " + e.at(0) + " " + e.at(1), Name: e.at(0)})
		case e.Provider == "Microsoft-Windows-WindowsUpdateClient" && e.ID == 19:
			t := first(e.Named["updateTitle"], e.at(0))
			if !strings.Contains(t, "Defender") && !strings.Contains(t, "Security Intelligence") { // 病毒库每天都更新
				out = append(out, Install{At: e.At, Text: "系统更新 " + t, Name: t})
			}
		case e.Provider == "Service Control Manager" && e.ID == 7045:
			path := e.at(1)
			i := Install{At: e.At, Text: "新增服务或驱动 " + e.at(0) + "（" + redact.Command(path) + "）", Name: e.at(0)}
			if n := strings.LastIndexByte(path, '\\'); n > 0 {
				i.Dirs = []string{strings.Trim(path[:n], `"`)}
			}
			i.Kernel = strings.Contains(strings.ToLower(path), `system32\drivers\`)
			out = append(out, i)
		}
	}
	return out
}

// Report 是错误部分的结果。
type Report struct {
	Problems []*Problem `json:"problems"`
	Oldest   time.Time  `json:"oldest"` // 日志最早到什么时候
}

// Group 把日志合并成问题。owner 根据文件位置找出它属于哪个软件，可为 nil。
func Group(events []Event, since, oldest, now time.Time, installs []Install, owner func(path string) string) Report {
	sort.SliceStable(events, func(i, j int) bool { return events[i].At.Before(events[j].At) })
	byKey := map[string]*Problem{}
	crashes := map[string]time.Time{} // 程序 → 最近一次崩溃，用来合并同一次崩溃的几条记录
	lastCrash := map[string]*Problem{}
	var boot time.Time // 最近一次异常重启
	var bootKey string
	updated := map[string]time.Time{}
	for _, e := range events {
		if e.Provider == "Microsoft-Windows-WindowsUpdateClient" && e.ID == 19 {
			updated["update\\"+strings.ToLower(first(e.Named["updateTitle"], e.at(0)))] = e.At
		}
	}
	var list []*Problem
	for _, e := range events {
		p, ok := classify(e)
		if !ok {
			continue
		}
		// 同一次崩溃会留下几条记录：.NET 的、普通的、错误报告的。
		if n := ""; len(p.names) > 0 {
			n = strings.ToLower(p.names[0])
			switch kind, _, _ := strings.Cut(p.key, `\`); kind {
			case "crash", "net", "wer", "hang":
				if t, ok := crashes[n]; ok && e.At.Sub(t) < 30*time.Second && e.At.Sub(t) >= 0 {
					old := lastCrash[n]
					if ok, _, _ := strings.Cut(old.key, `\`); ok != kind {
						if ok == "net" && kind == "crash" { // 异常信息比 0xe0434352 有用，把文件位置补过去
							old.paths = append(old.paths, p.paths...)
						}
						continue
					}
				}
				crashes[n] = e.At
			}
		}
		// 蓝屏后重启会同时留下 41、6008 和 1001。
		if strings.HasPrefix(p.key, "power") || strings.HasPrefix(p.key, "bsod") {
			if e.At.Sub(boot) < 5*time.Minute {
				if strings.HasPrefix(bootKey, "power") && p.key != "power" {
					if old := byKey[bootKey]; old != nil { // 换成更具体的说法
						if old.Count--; old.Count == 0 {
							delete(byKey, bootKey)
						}
					}
				} else {
					continue
				}
			}
			boot, bootKey = e.At, p.key
		}
		q := byKey[p.key]
		if q == nil {
			c := p
			q = &c
			q.First = e.At
			byKey[p.key] = q
			list = append(list, q)
		}
		q.Count++
		q.Last = e.At
		q.paths = append(q.paths, p.paths...)
		if p.Detail != "" {
			q.Detail = p.Detail
		}
		if p.Severity > q.Severity {
			q.Severity = p.Severity
		}
		if len(p.names) > 0 {
			lastCrash[strings.ToLower(p.names[0])] = q
		}
	}
	r := Report{Oldest: oldest}
	for _, p := range list {
		if byKey[p.key] != p || p.Last.Before(since) {
			continue
		}
		if t, ok := updated[p.key]; ok && t.After(p.Last) {
			p.Fixed, p.Severity = true, Ignore
		}
		// 很久以前只出现过一次的小问题，不值得花时间。
		if p.Severity == Notice && p.Count == 1 && now.Sub(p.Last) > 14*24*time.Hour {
			p.Severity = Ignore
		}
		if owner != nil {
			for _, f := range p.paths {
				if p.Software = owner(f); p.Software != "" {
					break
				}
			}
		}
		if !p.Unclear && p.Severity > Ignore {
			p.link(installs, oldest)
		}
		r.Problems = append(r.Problems, p)
	}
	sort.SliceStable(r.Problems, func(i, j int) bool {
		a, b := r.Problems[i], r.Problems[j]
		if a.Severity != b.Severity {
			return a.Severity > b.Severity
		}
		return a.Last.After(b.Last)
	})
	return r
}

var reWord = regexp.MustCompile(`[\p{L}\d]+`)

// 太常见、不能说明是同一个软件的词。
var common = map[string]bool{"microsoft": true, "windows": true, "update": true, "service": true, "server": true, "setup": true, "driver": true, "helper": true, "host": true, "x64": true, "x86": true, "edition": true, "launcher": true, "client": true}

// link 找出第一次出错之前的改动。只看第一次，因为之后的改动不可能是起因。
func (p *Problem) link(installs []Install, oldest time.Time) {
	// 错误在日志开头就有时，真正的第一次可能更早，时间上的先后没有意义。
	if p.First.Sub(oldest) < 24*time.Hour {
		return
	}
	var same, near []Link
	for _, in := range installs {
		d := p.First.Sub(in.At)
		if in.Day {
			d = max(d, 0)
			if in.At.After(p.First) && in.At.Local().Format("20060102") != p.First.Local().Format("20060102") {
				continue
			}
		}
		if d < 0 || d > 30*24*time.Hour {
			continue
		}
		if p.about(in) {
			same = append(same, Link{in.At, in.Text, "涉及同一个软件，并且在第一次出错之前", true})
		} else if d <= 24*time.Hour && (!in.Kernel || p.lowLevel()) {
			near = append(near, Link{in.At, in.Text, "只是时间接近，不能说明是它造成的", false})
		}
	}
	latest := func(l []Link, n int) []Link {
		sort.SliceStable(l, func(i, j int) bool { return l[i].At.After(l[j].At) })
		return l[:min(n, len(l))]
	}
	p.Links = append(latest(same, 3), latest(near, 3)...)
}

func (p *Problem) about(in Install) bool {
	for _, f := range p.paths {
		for _, d := range in.Dirs {
			if len(d) > 3 && model.Within(f, d) && !model.Within(d, `C:\Windows`) {
				return true
			}
		}
	}
	if p.Software != "" && strings.EqualFold(p.Software, in.Name) {
		return true
	}
	for _, f := range p.paths {
		if model.Within(f, `C:\Windows`) {
			return false // 系统自带的程序，名字碰巧相同不算
		}
	}
	// 软件名里第一个有辨识度的词，要和程序名相同。
	for _, w := range reWord.FindAllString(strings.ToLower(in.Name), -1) {
		if common[w] {
			continue
		}
		for _, n := range p.names {
			if n = strings.TrimSuffix(strings.ToLower(n), ".exe"); len(n) >= 4 && n == w {
				return true
			}
		}
		break
	}
	return false
}

// lowLevel 表示问题出在驱动或硬件这一层。
func (p *Problem) lowLevel() bool {
	kind, _, _ := strings.Cut(p.key, `\`)
	return strings.Contains("bsod power display whea pnp disk", kind)
}
