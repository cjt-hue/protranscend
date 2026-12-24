package collect

import (
	"testing"

	"github.com/cjt-hue/protranscend/internal/model"
)

func TestPackGUID(t *testing.T) {
	// 7-Zip 24.09 x64 的产品编号及其在 Installer 目录里的写法
	if got := packGUID("{23170F69-40C1-2702-2409-000001000000}"); got != "96F071321C0420724290000010000000" {
		t.Error(got)
	}
}

func TestProgramDir(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Program Files\nodejs\node.exe`:                `C:\Program Files\nodejs`,
		`C:\Program Files\Common Files\X\a.dll`:           `C:\Program Files\Common Files\X`,
		`C:\Users\u\AppData\Local\Programs\Foo\bin\a.exe`: `C:\Users\u\AppData\Local\Programs\Foo`,
		`C:\Windows\System32\a.dll`:                       ``,
		`D:\Tools\a.exe`:                                  `D:\Tools`,
	} {
		if got := programDir(in); got != want {
			t.Errorf("%s -> %s", in, got)
		}
	}
}

func TestParseTask(t *testing.T) {
	cmd, author := parseTask(`<?xml version="1.0" encoding="UTF-16"?><Task><RegistrationInfo><Author>PC\u</Author></RegistrationInfo>
		<Actions><Exec><Command>"C:\a b\x.exe"</Command><Arguments>--token=zzz /q</Arguments></Exec><ComHandler><ClassId>{1}</ClassId></ComHandler></Actions></Task>`)
	if cmd != `"C:\a b\x.exe" --token=*** /q ; COM {1}` || author != `PC\u` {
		t.Error(cmd, author)
	}
}

// 在真实系统上各跑一遍，确认能读到内容，并且连续两次结果一致。
func TestCollectorsAreStable(t *testing.T) {
	c := &Context{Secret: []byte("k"), Prev: model.State{}, Now: model.State{}}
	for _, col := range All() {
		a, err := col.Collect(c)
		if err != nil {
			t.Errorf("%s: %v", col.Category, err)
			continue
		}
		c.Now[col.Category], c.Prev[col.Category] = a, a
		b, err := col.Collect(c)
		if err != nil {
			t.Errorf("%s: %v", col.Category, err)
			continue
		}
		for _, ch := range model.Diff(col.Category, a, b) {
			t.Errorf("%s 连续两次读取不一致: %+v %+v", col.Category, ch.Old, ch.New)
		}
		if len(a) == 0 && col.Category != model.Download && col.Category != model.Autostart {
			t.Errorf("%s 没有读到任何内容", col.Category)
		}
		t.Logf("%s: %d", col.Category, len(a))
	}
	n, dirs := 0, 0
	for k, it := range c.Now[model.Software] {
		if len(k) > 38 && k[len(k)-38] == '{' {
			n++
			if it.Get("msidir") != "" || it.Get("location") != "" {
				dirs++
			}
		}
	}
	t.Logf("MSI 软件 %d 个，其中 %d 个知道安装目录", n, dirs)
}
