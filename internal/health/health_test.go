package health

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/cjt-hue/protranscend/internal/model"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func day(d float64) time.Time { return t0.Add(time.Duration(d * 24 * float64(time.Hour))) }

func ev(provider string, id, level int, at time.Time, data ...string) Event {
	return Event{Provider: provider, ID: id, Level: level, At: at, Data: data, Named: map[string]string{}}
}

func crash(at time.Time, app, code string) Event {
	return ev("Application Error", 1000, 2, at, app, "1.0", "", "x.dll", "", "", code, "", "", "", `C:\Program Files\Foo\`+app, `C:\Program Files\Foo\x.dll`)
}

func TestParseEvent(t *testing.T) {
	e, err := ParseEvent(`<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Microsoft-Windows-Kernel-Power' Guid='{x}'/><EventID>41</EventID><Level>1</Level><TimeCreated SystemTime='2026-12-01T10:00:00.1234567Z'/></System><EventData><Data Name='BugcheckCode'>209</Data><Data Name='PowerButtonTimestamp'>0</Data></EventData></Event>`)
	if err != nil || e.ID != 41 || e.At.Year() != 2026 {
		t.Fatal(e, err)
	}
	if p, ok := classify(e); !ok || p.Title != "蓝屏，代码 0xD1" || p.Severity != Serious || p.Meaning == "" {
		t.Errorf("%+v", p)
	}
}

func TestGroup(t *testing.T) {
	events := []Event{
		crash(day(10), "foo.exe", "c0000135"), crash(day(11), "foo.exe", "0xc0000135"), crash(day(12), "foo.exe", "c0000135"),
		ev(".NET Runtime", 1026, 2, day(13), "Application: net.exe\nCoreCLR Version: 1\nDescription: The process was terminated\nException Info: System.IO.FileNotFoundException: a.dll"),
		ev("Application Error", 1000, 2, day(13).Add(time.Second), "net.exe", "1", "", "KERNELBASE.dll", "", "", "e0434352"),
		// 蓝屏：同一次重启的三条记录
		{Provider: "Microsoft-Windows-Kernel-Power", ID: 41, Level: 1, At: day(14), Named: map[string]string{"BugcheckCode": "0"}},
		ev("EventLog", 6008, 2, day(14).Add(5*time.Second), "09:00", "x"),
		ev("Microsoft-Windows-WER-SystemErrorReporting", 1001, 1, day(14).Add(40*time.Second), "0x0000009f (0x3, 0x4)"),
		{Provider: "Microsoft-Windows-WindowsUpdateClient", ID: 20, Level: 2, At: day(15), Named: map[string]string{"updateTitle": "KB1", "errorCode": "0x80070002"}},
		{Provider: "Microsoft-Windows-WindowsUpdateClient", ID: 19, Level: 4, At: day(16), Named: map[string]string{"updateTitle": "KB1"}},
		ev("Microsoft-Windows-DistributedCOM", 10016, 2, day(16)),
		ev("Service Control Manager", 7000, 2, day(16), "FooSvc", "%%2"),
		ev("Service Control Manager", 7000, 2, day(17), "FooSvc", "%%2"),
	}
	in := []Install{{At: day(9.8), Text: "安装 Foo", Name: "Foo 2.0", Dirs: []string{`C:\Program Files\Foo`}}, {At: day(9.9), Text: "安装 Bar", Name: "Bar"}, {At: day(10.5), Text: "安装 Foo 之后", Name: "Foo"}, {At: day(5), Text: "安装 Old", Name: "Old"}}
	r := Group(events, day(0), day(1), day(18), in, func(p string) string {
		if model.Within(p, `C:\Program Files\Foo`) {
			return "Foo 2.0"
		}
		return ""
	})
	got := map[string]*Problem{}
	for _, p := range r.Problems {
		got[p.Title] = p
	}
	foo := got["foo.exe 崩溃"]
	if foo == nil || foo.Count != 3 || foo.Software != "Foo 2.0" || len(foo.Links) != 2 {
		t.Fatalf("%+v", foo)
	}
	if !foo.Links[0].Same || foo.Links[0].Text != "安装 Foo" || foo.Links[1].Same || foo.Links[1].Text != "安装 Bar" {
		t.Errorf("%+v", foo.Links)
	}
	if n := got["net.exe 崩溃"]; n == nil || n.Count != 1 || !strings.Contains(n.Detail, "FileNotFound") {
		t.Errorf("%+v", n)
	}
	if b := got["蓝屏，代码 0x9F"]; b == nil || b.Count != 1 || r.Problems[0] != b || got["电脑没有正常关机就重启了"] != nil {
		t.Errorf("%+v", b)
	}
	if u := got["系统更新失败：KB1"]; u == nil || !u.Fixed || u.Severity != Ignore {
		t.Errorf("%+v", u)
	}
	if s := got["服务 FooSvc 启动失败"]; s == nil || s.Count != 2 || s.Meaning != "找不到文件" {
		t.Errorf("%+v", s)
	}
	if d := got["系统组件的权限提示（DistributedCOM）"]; d == nil || d.Severity != Ignore {
		t.Errorf("%+v", d)
	}
	// 日志一开头就有的错误，不能推断是哪次改动之后开始的
	if r := Group([]Event{crash(day(10), "foo.exe", "c0000005"), crash(day(17), "foo.exe", "c0000005")}, day(0), day(9.9), day(18), in, nil); len(r.Problems[0].Links) != 0 {
		t.Errorf("%+v", r.Problems[0].Links)
	}
}

func TestWER(t *testing.T) {
	text := "Version=1\r\nEventType=APPCRASH\r\nEventTime=" + "134250000000000000" + "\r\nSig[0].Name=x\r\nSig[0].Value=old.exe\r\nSig[1].Value=2.0\r\nSig[3].Value=m.dll\r\nSig[6].Value=c0000005\r\nAppPath=C:\\a\\old.exe\r\n"
	b := []byte{0xff, 0xfe}
	for _, u := range utf16.Encode([]rune(text)) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	e, ok := ParseWER(b)
	if !ok || e.At.Year() != 2026 {
		t.Fatal(e, ok)
	}
	p, _ := classify(e)
	if p.Title != "old.exe 崩溃" || p.paths[0] != `C:\a\old.exe` {
		t.Errorf("%+v", p)
	}
	same := e
	same.At = e.At.Add(3 * time.Second)
	if n := len(Merge([]Event{same}, []Event{e})); n != 1 {
		t.Error("同一次崩溃不应算两次", n)
	}
	if n := len(Merge(nil, []Event{e})); n != 1 {
		t.Error(n)
	}
}

func TestCheck(t *testing.T) {
	it := func(kv ...string) *model.Item {
		a := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			a[kv[i]] = kv[i+1]
		}
		return &model.Item{Attrs: a}
	}
	st := model.State{
		model.Env:     {`system\PATH`: it("name", "Path", "value", `C:\ok;C:\gone;C:\OK\`, "type", "REG_EXPAND_SZ"), `user\PATH`: it("name", "Path", "value", `%USERPROFILE%\bin`, "type", "REG_SZ")},
		model.Setting: {`proxy\user`: it("name", "系统代理", "state", "开启", "server", "http=127.0.0.1:7890;https=127.0.0.1:7890")},
		model.Service: {"a": it("name", "a", "path", `C:\gone\a.exe`, "start", "自动"), "b": it("name", "b", "path", `C:\gone\b.exe`, "start", "禁用"), "c": it("name", "c", "path", `C:\ok\c.exe`)},
	}
	p := Probe{Exists: func(p string) bool { return !strings.Contains(p, "gone") }, Listening: func(string) bool { return false }, Homes: map[string]string{"JAVA_HOME": `C:\gone\jdk`}}
	var all []string
	for _, i := range Check(st, p) {
		all = append(all, i.Title)
	}
	s := strings.Join(all, "\n")
	for _, want := range []string{"不会展开", "1 个目录已经不存在", "1 个目录重复", "指向不存在的目录", "7890 端口", "1 个后台服务"} {
		if !strings.Contains(s, want) {
			t.Errorf("缺少 %q：\n%s", want, s)
		}
	}
	p.Listening = func(string) bool { return true }
	for _, i := range Check(st, p) {
		if strings.Contains(i.Title, "端口") {
			t.Error("端口有程序在用时不是问题")
		}
	}
}
