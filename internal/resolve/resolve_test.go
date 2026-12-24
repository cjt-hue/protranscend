package resolve

import (
	"testing"

	"github.com/cjt-hue/protranscend/internal/model"
)

type world struct {
	st      model.State
	changes []*model.Change
	snap    int64
}

func path(raw, expanded string) *model.Item {
	return &model.Item{Attrs: map[string]string{"value": raw, "expanded": expanded}}
}

func exe(p, ver string) *model.Item {
	return &model.Item{Attrs: map[string]string{"path": p, "version": ver}}
}

func newWorld() *world {
	w := &world{st: model.State{model.Env: {}, model.PathExe: {}}}
	w.put(model.Env, `system\PATH`, path(`C:\Windows;C:\Py312`, `C:\Windows;C:\Py312`))
	w.put(model.PathExe, `c:\py312\python.exe`, exe(`C:\Py312\python.exe`, "3.12"))
	w.changes = nil
	return w
}

// step 把一批变化作为一次快照应用。
func (w *world) step(f func()) {
	w.snap++
	before := w.st.Clone()
	n := len(w.changes)
	f()
	MarkDerived(before, w.st, w.changes[n:])
}

func (w *world) put(cat model.Category, key string, it *model.Item) {
	if it != nil {
		it.Key = key
	}
	c := &model.Change{SnapID: w.snap, Category: cat, Key: key, Old: w.st[cat][key], New: it, Kind: model.Modified}
	if c.Old == nil {
		c.Kind = model.Added
	} else if it == nil {
		c.Kind = model.Removed
	}
	w.changes = append(w.changes, c)
	w.st.Apply(c)
}

func TestPathPrepended(t *testing.T) {
	w := newWorld()
	w.step(func() {
		p := `D:\Anaconda3;C:\Windows;C:\Py312`
		w.put(model.Env, `system\PATH`, path(p, p))
		w.put(model.PathExe, `d:\anaconda3\python.exe`, exe(`D:\Anaconda3\python.exe`, "3.9"))
		w.put(model.PathExe, `d:\anaconda3\pip.exe`, exe(`D:\Anaconda3\pip.exe`, ""))
	})
	w.step(func() { w.put(model.PathExe, `c:\windows\foo.exe`, exe(`C:\Windows\foo.exe`, "")) })

	h := History(w.st, w.changes, "Python")
	if len(h) != 1 {
		t.Fatalf("应有 1 次改变，得到 %d", len(h))
	}
	if h[0].Before.Path() != `C:\Py312\python.exe` || h[0].After.Path() != `D:\Anaconda3\python.exe` {
		t.Errorf("前后不对: %s -> %s", h[0].Before.Path(), h[0].After.Path())
	}
	if len(h[0].Changes) != 1 || h[0].Changes[0].Key != `system\PATH` {
		t.Errorf("原因应只有 PATH: %+v", h[0].Changes)
	}
	if all := All(w.st, "python"); len(all) != 2 {
		t.Errorf("应看到被挡住的旧版本: %d", len(all))
	}
}

func TestAppendedPathIsNotCulprit(t *testing.T) {
	w := newWorld()
	w.step(func() {
		p := `C:\Windows;C:\Py312;D:\Other`
		w.put(model.Env, `system\PATH`, path(p, p))
		w.put(model.PathExe, `d:\other\python.exe`, exe(`D:\Other\python.exe`, "2.7"))
	})
	if h := History(w.st, w.changes, "python"); len(h) != 0 {
		t.Errorf("加在末尾不影响结果: %+v", h)
	}
}

func TestShadowedByNewFileInExistingDir(t *testing.T) {
	w := newWorld()
	w.step(func() {
		w.put(model.PathExe, `c:\windows\python.bat`, exe(`C:\Windows\python.bat`, ""))
		// 同一次快照里无关的 PATH 改动不能被当成原因。
		p := `C:\Windows;C:\Py312;E:\x`
		w.put(model.Env, `system\PATH`, path(p, p))
	})
	h := History(w.st, w.changes, "python")
	if len(h) != 1 || len(h[0].Changes) != 1 || h[0].Changes[0].Key != `c:\windows\python.bat` {
		t.Fatalf("原因应是新文件: %+v", h)
	}
}

func TestIndirectVariable(t *testing.T) {
	w := newWorld()
	w.put(model.Env, `system\JAVA_HOME`, path(`C:\jdk17`, ""))
	w.put(model.Env, `system\PATH`, path(`%JAVA_HOME%\bin`, `C:\jdk17\bin`))
	w.put(model.PathExe, `c:\jdk17\bin\java.exe`, exe(`C:\jdk17\bin\java.exe`, "17"))
	w.changes = nil
	w.step(func() {
		w.put(model.Env, `system\JAVA_HOME`, path(`C:\jdk8`, ""))
		w.put(model.Env, `system\PATH`, path(`%JAVA_HOME%\bin`, `C:\jdk8\bin`))
		w.put(model.PathExe, `c:\jdk8\bin\java.exe`, exe(`C:\jdk8\bin\java.exe`, "8"))
		w.put(model.PathExe, `c:\jdk17\bin\java.exe`, nil)
	})
	h := History(w.st, w.changes, "java")
	if len(h) != 1 || len(h[0].Changes) != 1 || h[0].Changes[0].Key != `system\JAVA_HOME` {
		t.Fatalf("根本原因应是 JAVA_HOME: %+v", h)
	}
	if !w.changes[1].Derived() || w.changes[0].Derived() {
		t.Error("PATH 应标为附带变化，JAVA_HOME 不应")
	}
}

func TestRemovedAndUpgraded(t *testing.T) {
	w := newWorld()
	w.step(func() { w.put(model.PathExe, `c:\py312\python.exe`, exe(`C:\Py312\python.exe`, "3.13")) })
	w.step(func() { w.put(model.PathExe, `c:\py312\python.exe`, nil) })
	h := History(w.st, w.changes, "python")
	if len(h) != 2 || h[0].After != nil || h[1].Before.Item.Get("version") != "3.12" {
		t.Fatalf("应依次是删除、升级: %+v", h)
	}
}

func TestPathExtOrderAndUserPath(t *testing.T) {
	w := newWorld()
	w.put(model.Env, `user\PATH`, path(`C:\U`, `C:\U`))
	w.put(model.PathExe, `c:\u\tool.cmd`, exe(`C:\U\tool.cmd`, ""))
	w.put(model.PathExe, `c:\u\tool.exe`, exe(`C:\U\tool.exe`, ""))
	if m := First(w.st, "tool"); m.Path() != `C:\U\tool.exe` || m.Entry.Scope != model.ScopeUser {
		t.Errorf("exe 应先于 cmd: %+v", m)
	}
	if m := First(w.st, "tool.cmd"); m.Path() != `C:\U\tool.cmd` {
		t.Error("写了扩展名就应精确匹配")
	}
	w.put(model.Env, `system\PATHEXT`, path(`.CMD;.EXE`, ""))
	if m := First(w.st, "tool"); m.Path() != `C:\U\tool.cmd` {
		t.Error("应遵守 PATHEXT 的顺序")
	}
}

func TestExpand(t *testing.T) {
	env := map[string]string{"A": `%B%\x`, "B": `C:\b`, "L": "%L%"}
	look := func(n string) (string, bool) { v, ok := env[n]; return v, ok }
	for in, want := range map[string]string{`%a%;%None%`: `C:\b\x;%None%`, `%L%`: `%L%`, `100%`: `100%`} {
		if got := Expand(in, look); got != want {
			t.Errorf("%s -> %s", in, got)
		}
	}
}

func TestPathDelta(t *testing.T) {
	a, r, re := PathDelta(`C:\a;C:\b;C:\c`, `C:\c\;C:\a;D:\new`)
	if len(a) != 1 || len(r) != 1 || !re {
		t.Error(a, r, re)
	}
	if a, r, re := PathDelta(`C:\a;C:\b`, `c:\A\;C:\b;C:\a`); len(a)+len(r) != 0 || re {
		t.Error("大小写、结尾斜杠和重复项不算变化")
	}
}

// PATH 和它引用的变量同时改变时，要指出真正有影响的那一个。
func TestVariableAndPathChangeTogether(t *testing.T) {
	w := newWorld()
	w.put(model.Env, `system\JAVA_HOME`, &model.Item{Attrs: map[string]string{"hash": "1"}})
	w.put(model.Env, `system\PATH`, path(`%JAVA_HOME%\bin;%W%\x`, `C:\jdk17\bin;C:\W\x`))
	w.put(model.PathExe, `c:\jdk17\bin\java.exe`, exe(`C:\jdk17\bin\java.exe`, "17"))
	w.put(model.PathExe, `c:\w\x\tool.exe`, exe(`C:\W\x\tool.exe`, "1"))
	w.changes = nil
	w.step(func() {
		w.put(model.Env, `system\JAVA_HOME`, &model.Item{Attrs: map[string]string{"hash": "2"}})
		w.put(model.Env, `system\PATH`, path(`C:\new;%JAVA_HOME%\bin;%W%\x`, `C:\new;C:\jdk8\bin;C:\W\x`))
		w.put(model.PathExe, `c:\jdk8\bin\java.exe`, exe(`C:\jdk8\bin\java.exe`, "8"))
		w.put(model.PathExe, `c:\new\tool.exe`, exe(`C:\new\tool.exe`, "2"))
	})
	for name, key := range map[string]string{"java": `system\JAVA_HOME`, "tool": `system\PATH`} {
		h := History(w.st, w.changes, name)
		if len(h) != 1 || len(h[0].Changes) != 1 || h[0].Changes[0].Key != key {
			t.Errorf("%s 的原因应是 %s: %+v", name, key, h)
		}
	}
}

func TestReferencedVariableRemoved(t *testing.T) {
	w := newWorld()
	w.put(model.Env, `system\JAVA_HOME`, &model.Item{Attrs: map[string]string{"hash": "3"}})
	w.put(model.Env, `system\PATH`, path(`%JAVA_HOME%\bin;%W%\x`, `C:\jdk17\bin;C:\W\x`))
	w.put(model.PathExe, `c:\jdk17\bin\java.exe`, exe(`C:\jdk17\bin\java.exe`, "17"))
	w.changes = nil
	w.step(func() {
		w.put(model.Env, `system\JAVA_HOME`, nil)
		w.put(model.Env, `system\PATH`, path(`%JAVA_HOME%\bin;%W%\x;C:\noise`, `%JAVA_HOME%\bin;C:\W\x;C:\noise`))
		w.put(model.PathExe, `c:\jdk17\bin\java.exe`, nil)
	})
	h := History(w.st, w.changes, "java")
	if len(h) != 1 || len(h[0].Changes) != 1 || h[0].Changes[0].Key != `system\JAVA_HOME` {
		t.Fatalf("根本原因应是 JAVA_HOME: %+v", h)
	}
}
