package attribute

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/store"
)

var t0 = time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

type fixture struct {
	in  Input
	rec uint64
}

func (f *fixture) change(snapSec int, cat model.Category, key string, attrs map[string]string) *model.Change {
	c := &model.Change{ID: int64(len(f.in.Changes) + 1), SnapID: int64(snapSec), After: at(snapSec - 60), At: at(snapSec),
		Category: cat, Key: key, Kind: model.Added, New: &model.Item{Key: key, Attrs: attrs}, Extra: map[string]string{}}
	f.in.Changes = append(f.in.Changes, c)
	return c
}

func (f *fixture) proc(guid, parent, image, cmd string, sec int) {
	f.in.Processes = append(f.in.Processes, store.Process{GUID: guid, Parent: parent, Image: image, Command: cmd, Started: at(sec)})
}

func (f *fixture) write(guid, image, target string, sec int, file bool) {
	f.rec++
	f.in.Writes = append(f.in.Writes, store.Write{Record: f.rec, At: at(sec), GUID: guid, Image: image, Target: strings.ToLower(target), File: file})
}

const (
	msi = `C:\Windows\System32\msiexec.exe`
	scm = `C:\Windows\System32\services.exe`
	unK = `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\`
	env = `HKLM\System\CurrentControlSet\Control\Session Manager\Environment\`
)

// 两个软件在同一次快照里同时安装，只靠时间无法区分。
func twoInstalls() (*fixture, *model.Change, *model.Change) {
	f := &fixture{}
	f.proc("{ex}", "", `C:\Windows\explorer.exe`, "", -500)
	f.proc("{a}", "{ex}", `C:\Users\u\Downloads\a-setup.exe`, "", 1)
	f.proc("{a2}", "{a}", `C:\Users\u\AppData\Local\Temp\is-1\a.tmp`, "", 2)
	f.proc("{ac}", "{a2}", `C:\Windows\System32\cmd.exe`, "cmd /c setx", 5)
	f.proc("{ax}", "{ac}", `C:\Windows\System32\setx.exe`, "setx", 6)
	f.proc("{b}", "{ex}", `C:\Users\u\Downloads\b-setup.exe`, "", 3)
	f.write("{a2}", `C:\Users\u\AppData\Local\Temp\is-1\a.tmp`, unK+`AppA\DisplayName`, 20, false)
	f.write("{b}", `C:\Users\u\Downloads\b-setup.exe`, unK+`AppB\DisplayName`, 21, false)
	a := f.change(60, model.Software, `hklm64\appa`, map[string]string{"name": "AppA", "publisher": "A Inc.", "location": `C:\Program Files\AppA`})
	b := f.change(60, model.Software, `hklm64\appb`, map[string]string{"name": "AppB", "publisher": "B Ltd", "location": `C:\Program Files\AppB`})
	return f, a, b
}

func TestProcessEvidenceThroughShell(t *testing.T) {
	f, _, _ := twoInstalls()
	f.in.Downloads = model.Items{"x": {Attrs: map[string]string{"path": `C:\Users\u\Downloads\A-setup.exe`, "host": "dl.example.com"}}}
	c := f.change(60, model.Env, `system\FOO_HOME`, map[string]string{"hash": "1"})
	f.write("{ax}", `C:\Windows\System32\setx.exe`, env+"FOO_HOME", 7, false)
	r := Analyze(f.in)[c.ID]
	if r.Source != "安装 AppA" || r.Level != High || !r.Exact.Equal(at(7)) {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Origin, "dl.example.com") {
		t.Error("应说明安装包来源:", r.Origin)
	}
}

func TestServiceThroughBroker(t *testing.T) {
	f, _, _ := twoInstalls()
	c := f.change(60, model.Service, "bsvc", map[string]string{"path": `"C:\Program Files\AppB\svc.exe" -k`})
	f.write("{scm}", scm, `HKLM\System\CurrentControlSet\Services\bsvc\ImagePath`, 9, false)
	// 只有路径证据：推测。
	if r := Analyze(f.in)[c.ID]; r.Source != "安装 AppB" || r.Level != Medium {
		t.Fatalf("%+v", r)
	}
	// 日志显示服务程序由 B 的安装程序创建：可信度高。
	f.write("{b}", `C:\Users\u\Downloads\b-setup.exe`, `C:\Program Files\AppB\svc.exe`, 8, true)
	if r := Analyze(f.in)[c.ID]; r.Source != "安装 AppB" || r.Level != High {
		t.Fatalf("%+v", r)
	}
}

func TestTimeAloneNeverConcludes(t *testing.T) {
	f := &fixture{}
	f.change(60, model.Software, `hklm64\appa`, map[string]string{"name": "AppA", "location": `C:\Program Files\AppA`})
	c := f.change(60, model.Service, "x", map[string]string{"path": `D:\elsewhere\x.exe`})
	r := Analyze(f.in)[c.ID]
	if r.Source != "" || r.Level != Unknown || !reflect.DeepEqual(r.Maybe, []string{"安装 AppA"}) {
		t.Fatalf("只有时间接近时必须回答不确定: %+v", r)
	}
}

func TestSharedMsiBrokerIsAmbiguous(t *testing.T) {
	f := &fixture{}
	for _, n := range []string{"A", "B"} {
		f.write("{msi}", msi, unK+`App`+n+`\DisplayName`, 10, false)
		f.change(60, model.Software, `hklm64\app`+strings.ToLower(n), map[string]string{"name": "App" + n, "publisher": n + n})
	}
	c := f.change(60, model.Env, `system\X_HOME`, map[string]string{"hash": "1"})
	f.write("{msi}", msi, env+"X_HOME", 11, false)
	r := Analyze(f.in)[c.ID]
	if r.Level != Unknown || len(r.Maybe) != 2 {
		t.Fatalf("同一个 msiexec 装了两个软件，不能随便选一个: %+v", r)
	}
	f.in.Changes = append(f.in.Changes[:1:1], c) // 只剩一个候选
	if r := Analyze(f.in)[c.ID]; r.Source != "安装 AppA" || r.Level != Medium {
		t.Fatalf("%+v", r)
	}
}

func TestManualChange(t *testing.T) {
	f, _, _ := twoInstalls()
	f.proc("{sh}", "{ex}", `C:\Windows\System32\cmd.exe`, "cmd", 1)
	f.proc("{sx}", "{sh}", `C:\Windows\System32\setx.exe`, `setx JAVA_HOME C:\jdk8`, 30)
	c := f.change(60, model.Env, `user\JAVA_HOME`, map[string]string{"value": `C:\jdk8`})
	f.write("{sx}", `C:\Windows\System32\setx.exe`, `HKU\S-1-5-21-1\Environment\JAVA_HOME`, 31, false)
	r := Analyze(f.in)[c.ID]
	if r.Source != "setx.exe" || r.Level != High || !strings.Contains(r.Evidence[0].Text, "cmd.exe") {
		t.Fatalf("%+v", r)
	}
	// 系统变量的写入不能当成用户变量的写入。
	c2 := f.change(60, model.Env, `system\JAVA_HOME`, map[string]string{"value": `C:\jdk8`})
	if r := Analyze(f.in)[c2.ID]; r.Level != Unknown {
		t.Fatalf("%+v", r)
	}
}

func TestCommandBehindBroker(t *testing.T) {
	f := &fixture{}
	f.proc("{sc}", "", `C:\Windows\System32\sc.exe`, `sc create mysvc binPath= D:\x.exe`, 9)
	c := f.change(60, model.Service, "mysvc", map[string]string{"path": `D:\x.exe`})
	f.write("{scm}", scm, `HKLM\System\CurrentControlSet\Services\mysvc\ImagePath`, 10, false)
	if r := Analyze(f.in)[c.ID]; r.Source != "sc.exe" || r.Level != Medium {
		t.Fatalf("%+v", r)
	}
}

func TestOwnedByInstalledSoftware(t *testing.T) {
	f := &fixture{}
	f.in.Software = model.Items{"hklm64\\old": {Attrs: map[string]string{"name": "OldApp", "version": "1.0", "publisher": "Old Inc", "location": `C:\Program Files\Old`}}}
	c := f.change(60, model.Autostart, `hkcu\run\old`, map[string]string{"name": "Old", "regkey": `HKCU\X\Run`, "command": `"C:\Program Files\Old\up.exe" /bg`})
	if r := Analyze(f.in)[c.ID]; r.Source != "OldApp 1.0" || r.Level != Medium {
		t.Fatalf("%+v", r)
	}
	d := f.change(60, model.Autostart, `hkcu\run\z`, map[string]string{"name": "z", "regkey": `HKCU\X\Run`, "command": `D:\z.exe`})
	d.Extra["signer"] = "Old, Inc."
	if r := Analyze(f.in)[d.ID]; r.Level != Unknown {
		t.Fatalf("只有签名相同不足以下结论: %+v", r)
	}
}

func TestMergeComponents(t *testing.T) {
	f := &fixture{}
	for i, n := range []string{"Python 3.12 Core", "Python 3.12", "Python 3.12 Docs"} {
		a := map[string]string{"name": n, "publisher": "Python Software Foundation"}
		if i == 1 {
			a["uninstall"] = `"C:\Users\u\AppData\Local\Package Cache\{x}\python.exe" /uninstall`
		}
		f.change(60, model.Software, fmt.Sprint(`hkcu\`, i), a)
	}
	// 同一发布者、目录不同的两个产品不能合并。
	f.change(60, model.Software, `hklm64\p`, map[string]string{"name": "PyCharm", "publisher": "J", "location": `C:\Program Files\J\PyCharm`})
	f.change(60, model.Software, `hklm64\g`, map[string]string{"name": "GoLand", "publisher": "J", "location": `C:\Program Files\J\GoLand`})
	r := Analyze(f.in)
	if r[1].Group != r[2].Group || r[2].Group != r[3].Group || r[1].Source != "安装 Python 3.12" {
		t.Errorf("组件应合并: %+v %+v %+v", r[1], r[2], r[3])
	}
	if r[4].Group == r[5].Group {
		t.Error("不同产品被错误合并")
	}
}

func TestPaths(t *testing.T) {
	for in, want := range map[string][]string{
		`"C:\Program Files\A B\x.exe" --flag C:\data`: {`C:\Program Files\A B\x.exe`, `C:\data`},
		`C:\Program Files\A B\x.exe --flag`:           {`C:\Program Files\A B\x.exe`},
		`C:\a.executor\b.exe,0`:                       {`C:\a.executor\b.exe`},
		`MsiExec.exe /I{123}`:                         nil,
		`rundll32.exe "C:\P\a.dll",Main`:              {`C:\P\a.dll`},
		`cmd /c "D:\s\run.bat"`:                       {`D:\s\run.bat`},
		`C:\jdk 17`:                                   {`C:\jdk 17`},
	} {
		if got := Paths(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%s -> %q", in, got)
		}
	}
}

func TestSamePublisher(t *testing.T) {
	yes := [][2]string{{"Google LLC", "Google Inc."}, {"JetBrains s.r.o.", "JetBrains"}, {"Python Software Foundation", "Python"}, {"腾讯科技", "腾讯科技"}}
	no := [][2]string{{"Google LLC", "Good Inc"}, {"Inc.", "Inc."}, {"", "A"}}
	for _, p := range yes {
		if !samePublisher(p[0], p[1]) {
			t.Error("应相同:", p)
		}
	}
	for _, p := range no {
		if samePublisher(p[0], p[1]) {
			t.Error("不应相同:", p)
		}
	}
}
