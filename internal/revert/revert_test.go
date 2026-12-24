package revert

import (
	"strings"
	"testing"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
)

func item(kv ...string) *model.Item {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return &model.Item{Attrs: m}
}

func TestCheck(t *testing.T) {
	c := &model.Change{ID: 1, Category: model.Env, Key: `user\PATH`, Kind: model.Modified, Old: item("value", "A;B"), New: item("value", "C")}
	if err := Check(c, item("value", "C", "expanded", "x"), nil, nil); err != nil {
		t.Error("展开结果不同不影响撤销", err)
	}
	later := &model.Change{ID: 5, Category: model.Env, Key: `user\PATH`}
	err := Check(c, item("value", "C;D"), []*model.Change{c, later}, map[int64]*attribute.Result{5: {Source: "setx.exe"}})
	if err == nil || !strings.Contains(err.Error(), "#5（setx.exe）") {
		t.Error("后来又改过时必须停下，并指出是哪一次", err)
	}
	if err := Check(c, item("value", "A;B"), nil, nil); err == nil || !strings.Contains(err.Error(), "不需要") {
		t.Error(err)
	}
	if err := Check(c, nil, nil, nil); err == nil {
		t.Error("值已被删除，也算后来又改过")
	}
}

func TestSupported(t *testing.T) {
	ok := []*model.Change{
		{Category: model.Env}, {Category: model.Setting, Key: `proxy\user`}, {Category: model.Autostart, Key: `hkcu\run\x`, Kind: model.Removed, Old: item("raw", "1")},
		{Category: model.Autostart, Kind: model.Added, New: item("file", "x.lnk")}, {Category: model.Assoc, Old: item("class", "a"), New: item("class", "b")},
	}
	for _, c := range ok {
		if err := Supported(c); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	no := []*model.Change{
		{Category: model.Software, Kind: model.Removed}, {Category: model.Service, Kind: model.Modified}, {Category: model.Driver}, {Category: model.Setting, Key: `dns\a`}, {Category: model.Security},
		{Category: model.Env, Extra: map[string]string{"derived": "1"}}, {Category: model.Assoc, Old: item("choice", "a"), New: item("choice", "b")},
		{Category: model.Assoc, Old: item("exe", "a"), New: item("exe", "b")}, {Category: model.Autostart, Kind: model.Removed, Old: item("file", "x.lnk")},
	}
	for _, c := range no {
		if Supported(c) == nil {
			t.Errorf("不应支持: %+v", c)
		}
	}
}

func TestPackageCommand(t *testing.T) {
	pkg := func(kind model.Kind, manager, name, dir string) *model.Change {
		c := &model.Change{Category: model.Package, Kind: kind, New: item("manager", manager, "name", name, "dir", dir, "version", "2.0.0")}
		if kind == model.Modified {
			c.Old = item("manager", manager, "name", name, "dir", dir, "version", "1.0.0")
		}
		return c
	}
	for _, x := range []struct {
		c    *model.Change
		want string
	}{
		{pkg(model.Added, "npm", "@scope/x", `C:\R\npm\node_modules`), `npm --prefix C:\R\npm -g uninstall @scope/x`},
		{pkg(model.Modified, "npm", "x", `C:\R\npm\node_modules`), `npm --prefix C:\R\npm -g install x@1.0.0`},
		{pkg(model.Added, "pip", "x", `C:\Py\Lib\site-packages`), `C:\Py\python.exe -m pip uninstall -y x`},
	} {
		if got := strings.Join(Command(x.c), " "); got != x.want {
			t.Errorf("%s", got)
		}
	}
	for _, name := range []string{"--global", "a b", "a&calc", "../x"} {
		if Supported(pkg(model.Added, "npm", name, `C:\a\node_modules`)) == nil {
			t.Errorf("不应接受 %q", name)
		}
	}
}

func TestEditHosts(t *testing.T) {
	const in = "# 注释 a.com\r\n127.0.0.1 localhost\r\n1.1.1.1 A.com b.com # 说明\r\n"
	if got := EditHosts(in, "a.com", ""); got != "# 注释 a.com\r\n127.0.0.1 localhost\r\n1.1.1.1 b.com # 说明\r\n" {
		t.Errorf("%q", got)
	}
	if got := EditHosts(in, "b.com", "2.2.2.2"); !strings.HasSuffix(got, "1.1.1.1 A.com # 说明\r\n2.2.2.2 b.com\r\n") {
		t.Errorf("%q", got)
	}
}

func TestMergePath(t *testing.T) {
	for _, x := range []struct{ name, old, new, now, want string }{
		{"之后又加了一项", `A;B;C`, `X;A;B;C`, `X;A;B;C;D`, `A;B;C;D`},
		{"删掉的放回原位", `A;B;C`, `A;C`, `A;C;D`, `A;B;C;D`},
		{"被整个覆盖后又有软件加了一项", `A;%B%\b;C`, `C:\only`, `C:\only;D`, `A;%B%\b;C;D`},
		{"setx 截断留下半截目录", `A;C:\long\dir;C`, `A;C:\lon`, `Z;A;C:\lon`, `Z;A;C:\long\dir;C`},
		{"大小写和结尾斜杠不同也算同一项", `A;B`, `A;B;C:\x`, `a;b;c:\X\;D`, `a;b;D`},
	} {
		if got, ok := MergePath(x.old, x.new, x.now); !ok || got != x.want {
			t.Errorf("%s：%s", x.name, got)
		}
	}
	if _, ok := MergePath("A;B", "B;A", "B;A;C"); ok {
		t.Error("只调整过顺序时不应合并")
	}
	c := &model.Change{ID: 1, Category: model.Env, Key: `user\PATH`, Kind: model.Modified, Old: item("name", "Path", "value", `%A%\b;B`, "type", "REG_EXPAND_SZ"), New: item("name", "Path", "value", `%A%\b;B;X`, "type", "REG_SZ")}
	p, err := Rebase(c, item("name", "Path", "value", `%A%\b;B;X;D`, "type", "REG_SZ"), nil, nil)
	if err != nil || p.Old.Get("value") != `%A%\b;B;D` || p.Old.Get("type") != "REG_EXPAND_SZ" {
		t.Error(p, err)
	}
	if p, err := Rebase(c, c.New, nil, nil); err != nil || p != c {
		t.Error("没有后续改动时应原样写回", err)
	}
}
