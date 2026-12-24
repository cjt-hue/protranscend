package engine_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/platform"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/store"
)

// fake 是一台假电脑：测试直接改 st，再调用 Snap。
type fake struct {
	st       model.State
	fail     map[model.Category]bool
	elevated bool
	events   []string
	now      time.Time
	e        *engine.Engine
}

func newFake(t *testing.T) *fake {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f := &fake{st: model.State{}, fail: map[model.Category]bool{}, now: time.Date(2027, 3, 1, 9, 0, 0, 0, time.Local)}
	sys := engine.System{
		Elevated: func() bool { return f.elevated }, WinDir: `C:\Windows`,
		Signer: func(p string) string {
			if strings.Contains(p, "Anaconda") {
				return "Anaconda, Inc."
			}
			return ""
		},
		ReadSysmon: func(after uint64, each func(string) bool) error {
			for i, x := range f.events {
				if uint64(i+1) > after && !each(x) {
					break
				}
			}
			return nil
		},
	}
	for _, c := range model.AllCategories {
		f.st[c] = model.Items{}
		sys.Sources = append(sys.Sources, engine.Source{Category: c, Privileged: c == model.Task, Collect: func([]byte, model.State, model.State) (model.Items, error) {
			if f.fail[c] {
				return nil, errors.New("读不到")
			}
			return f.st.Clone()[c], nil
		}})
	}
	f.e = engine.New(s, sys)
	f.e.Now = func() time.Time { f.now = f.now.Add(time.Millisecond); return f.now }
	f.path(`C:\Windows;C:\Py312`)
	f.st[model.PathExe].Add(`c:\py312\python.exe`, map[string]string{"path": `C:\Py312\python.exe`, "version": "3.12"})
	return f
}

func (f *fake) path(v string) {
	f.st[model.Env].Add(`system\PATH`, map[string]string{"name": "Path", "value": v})
}

func (f *fake) event(id int, kv ...string) {
	s := fmt.Sprintf(`<Event><System><EventID>%d</EventID><EventRecordID>%d</EventRecordID></System><EventData><Data Name='UtcTime'>%s</Data>`,
		id, len(f.events)+1, f.now.UTC().Format("2006-01-02 15:04:05.000"))
	for i := 0; i < len(kv); i += 2 {
		s += fmt.Sprintf(`<Data Name='%s'>%s</Data>`, kv[i], kv[i+1])
	}
	f.events = append(f.events, s+`</EventData></Event>`)
}

func (f *fake) snap(t *testing.T, after time.Duration) *engine.Outcome {
	t.Helper()
	f.now = f.now.Add(after)
	o, err := f.e.Snap("test")
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func (f *fake) db(t *testing.T) *query.DB {
	t.Helper()
	d, err := query.Load(f.e.Store, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *fake) installAnaconda() {
	f.path(`D:\Anaconda3;C:\Windows;C:\Py312`)
	f.st[model.PathExe].Add(`d:\anaconda3\python.exe`, map[string]string{"path": `D:\Anaconda3\python.exe`, "version": "3.9"})
}

func (f *fake) registerAnaconda() {
	f.st[model.Software].Add(`hklm64\anaconda`, map[string]string{"name": "Anaconda3", "version": "2027.1", "publisher": "Anaconda, Inc.", "location": `D:\Anaconda3`})
}

// 方案里的示例：装完 Anaconda 后 python 变了。
func TestStory(t *testing.T) {
	f := newFake(t)
	if o := f.snap(t, 0); !o.Baseline || len(o.Changes) != 0 {
		t.Fatalf("%+v", o)
	}
	f.now = f.now.Add(10 * time.Minute)
	f.event(1, "ProcessGuid", "{s}", "ParentProcessGuid", "{ex}", "ProcessId", "9", "Image", `C:\Users\u\Downloads\Anaconda3-setup.exe`, "CommandLine", "setup")
	f.event(13, "ProcessGuid", "{s}", "Image", `C:\Users\u\Downloads\Anaconda3-setup.exe`, "TargetObject", `HKLM\System\CurrentControlSet\Control\Session Manager\Environment\Path`)
	f.installAnaconda()
	f.snap(t, 3*time.Second)

	// 软件还没登记时，只能说出是哪个程序写入的。
	a := f.db(t).Cmd("python", "")
	if len(a.Steps) != 1 || a.Steps[0].Causes[0].Result.Source != "Anaconda3-setup.exe" {
		t.Fatalf("%+v", a)
	}

	// 两分钟后安装程序登记自己，之前的变化应重新归到这次安装。
	f.now = f.now.Add(2 * time.Minute)
	f.event(13, "ProcessGuid", "{s}", "Image", `C:\Users\u\Downloads\Anaconda3-setup.exe`, "TargetObject", `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\Anaconda\DisplayName`)
	f.registerAnaconda()
	f.snap(t, 3*time.Second)

	d := f.db(t)
	a = d.Cmd("python", `C:\Windows;C:\Py312`)
	r := a.Steps[0].Causes[0].Result
	if r.Source != "安装 Anaconda3 2027.1" || r.Level != attribute.High {
		t.Fatalf("%+v", r)
	}
	text := a.Text(d, false)
	t.Log("\n" + text)
	for _, want := range []string{`现在：python → D:\Anaconda3\python.exe（3.9）`, `之前：python → C:\Py312\python.exe（3.12）`,
		`系统 PATH 新增 D:\Anaconda3（在最前面）`, "可信度：高", "当前终端还在用旧的环境变量", "1 个同名程序"} {
		if !strings.Contains(text, want) {
			t.Errorf("缺少 %q", want)
		}
	}
	log := query.LogText(d, d.Log(query.LogOptions{Since: f.now.Add(-time.Hour)}), query.LogOptions{Since: f.now.Add(-time.Hour)})
	t.Log("\n" + log)
	if strings.Count(log, "安装 Anaconda3") != 1 || strings.Contains(log, "命令文件") {
		t.Error("同一次安装应合成一组，附带的文件不单独列出")
	}
}

func TestWithoutSysmon(t *testing.T) {
	f := newFake(t)
	f.e.Sys.ReadSysmon = func(uint64, func(string) bool) error { return engine.ErrSysmonNoAccess }
	f.snap(t, 0)
	f.installAnaconda()
	f.registerAnaconda()
	if o := f.snap(t, time.Minute); len(o.Warnings) != 0 {
		t.Error("没有 Sysmon 是正常情况，不应警告:", o.Warnings)
	}
	r := f.db(t).Cmd("python", "").Steps[0].Causes[0].Result
	if r.Source != "安装 Anaconda3 2027.1" || r.Level != attribute.Medium {
		t.Errorf("没有日志时只能是推测: %+v", r)
	}
}

func TestFailuresAreNotRemovals(t *testing.T) {
	f := newFake(t)
	f.st[model.Service].Add("a", map[string]string{"name": "a"})
	f.st[model.Task].Add(`\t`, map[string]string{"name": `\t`})
	f.snap(t, 0)
	f.fail[model.Service] = true
	f.elevated = true
	delete(f.st[model.Task], `\t`)
	o := f.snap(t, time.Minute)
	if len(o.Changes) != 0 || len(o.Warnings) != 2 {
		t.Errorf("读取失败和权限不同都应跳过并说明: %+v", o)
	}
	f.fail[model.Service], f.elevated = false, false
	delete(f.st[model.Service], "a")
	if o := f.snap(t, time.Minute); len(o.Changes) != 2 {
		t.Errorf("恢复后应发现真正的变化: %+v", o.Changes)
	}
}

func TestCompareAndMarks(t *testing.T) {
	f := newFake(t)
	f.snap(t, 0)
	good := f.now
	f.installAnaconda()
	f.snap(t, time.Minute)
	f.st[model.Autostart].Add(`hkcu\run\x`, map[string]string{"name": "x", "command": `D:\x.exe`})
	f.snap(t, time.Minute)
	delete(f.st[model.Autostart], `hkcu\run\x`)
	f.snap(t, time.Minute)
	d := f.db(t)
	from, err := f.e.Store.StateAt(good)
	if err != nil {
		t.Fatal(err)
	}
	list := d.Compare(from, false)
	if len(list) != 1 || list[0].Change.Key != `system\PATH` {
		t.Errorf("装上又删掉的自启项不应出现在净差异里: %+v", list)
	}
}

func TestProcAndPortOwner(t *testing.T) {
	f := newFake(t)
	f.snap(t, 0)
	f.registerAnaconda()
	f.st[model.Autostart].Add(`hkcu\run\nav`, map[string]string{"name": "Nav", "command": `"D:\Anaconda3\nav.exe" --hidden`, "regkey": `hkcu\Run`})
	f.snap(t, time.Minute)
	d := f.db(t)
	run := []platform.Process{{PID: 7, Name: "Nav.exe", Path: `D:\Anaconda3\nav.exe`}}
	for _, q := range []string{"nav", "NAV.EXE", "7", `d:\anaconda3\nav.exe`} {
		l, err := d.Proc(q, run, `C:\Windows`)
		if err != nil || len(l) != 1 || l[0].Owner != "Anaconda3 2027.1" || len(l[0].Related) != 1 {
			t.Fatalf("%s: %+v %v", q, l, err)
		}
	}
	l, err := d.Proc("nav", nil, `C:\Windows`)
	if err != nil || len(l) != 1 || len(l[0].PIDs) != 0 {
		t.Fatalf("没在运行也应能从记录里查到: %+v %v", l, err)
	}
	t.Log("\n" + query.ProcText(d, l))
	if _, err := d.Proc("nothing", run, ""); err == nil {
		t.Error("找不到应说明")
	}
}

func TestWatchDebounce(t *testing.T) {
	f := newFake(t)
	notify := make(chan string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	var n atomic.Int32
	done := make(chan struct{})
	go func() {
		f.e.Watch(ctx, engine.WatchOptions{Quiet: 40 * time.Millisecond, MaxWait: time.Second, Interval: time.Hour}, notify, func(_ *engine.Outcome, err error) {
			if err != nil {
				t.Error(err)
			}
			n.Add(1)
		})
		close(done)
	}()
	for range 10 { // 一连串通知只应采集一次
		notify <- "x"
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	cancel()
	<-done
	if n.Load() != 2 {
		t.Errorf("启动一次加合并后一次，共 2 次: %d", n.Load())
	}
}
