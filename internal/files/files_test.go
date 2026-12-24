package files

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/store"
)

func TestProtectAndRestore(t *testing.T) {
	root := t.TempDir()
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	s, err := store.Open(filepath.Join(root, "data", "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	proj := filepath.Join(root, "proj")
	p := func(n string) string { return filepath.Join(proj, n) }
	put := func(n, text string) {
		os.MkdirAll(filepath.Dir(p(n)), 0o755)
		if err := os.WriteFile(p(n), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("a.txt", "one")
	put("sub/b.txt", "bee")
	put("c.txt", "see")
	put("same.txt", "same")
	put("node_modules/x.js", "x")
	clock := time.Now()
	k := New(s)
	k.Now = func() time.Time { clock = clock.Add(time.Second); return clock }
	if n, _, sk, err := k.Add(proj); err != nil || n != 4 || len(sk) != 0 {
		t.Fatal(n, sk, err)
	}
	if _, _, _, err := k.Add(p("sub")); err == nil {
		t.Error("重叠的文件夹应拒绝")
	}
	if n, err := k.Scan(); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	put("a.txt", "two!")
	os.RemoveAll(p("sub"))
	put("new.txt", "n")
	os.Chtimes(p("same.txt"), clock, clock)
	if n, err := k.Scan(); n != 3 || err != nil {
		t.Fatal(n, err)
	}
	put("a.txt", "three")
	put("c.txt", "ai")
	k.Scan()
	put("c.txt", "用户自己又改了")
	cs, err := s.FileChanges(time.Time{})
	if err != nil || len(cs) != 5 {
		t.Fatal(cs, err)
	}
	steps := Plan(cs, func(store.FileChange) bool { return false })
	if len(steps) != 4 {
		t.Fatalf("%+v", steps)
	}
	for _, st := range steps {
		if st.Path == p("c.txt") {
			if st.Err == nil {
				t.Error("之后又改过的文件不应覆盖")
			}
			continue
		}
		if st.Err != nil {
			t.Fatal(st.Path, st.Err)
		}
		if err := k.Apply(st); err != nil {
			t.Fatal(err)
		}
	}
	for n, want := range map[string]string{"a.txt": "one", "sub/b.txt": "bee", "c.txt": "用户自己又改了"} {
		if b, _ := os.ReadFile(p(n)); string(b) != want {
			t.Errorf("%s = %q", n, b)
		}
	}
	if _, err := os.Stat(p("new.txt")); err == nil {
		t.Error("新建的文件应移除")
	}
	// 文件夹整个不见时，不能记成全部删除
	k.Scan()
	before, _ := s.FileChanges(time.Time{})
	os.Rename(proj, proj+"-x")
	if _, err := k.Scan(); err == nil {
		t.Error("应报告读不到")
	}
	if after, _ := s.FileChanges(time.Time{}); len(after) != len(before) {
		t.Error("不应新增变化")
	}
	// 过期后只留现在的内容
	clock = clock.Add(Keep + 48*time.Hour)
	if err := k.Clean(); err != nil {
		t.Fatal(err)
	}
	n := 0
	filepath.WalkDir(k.Dir, func(_ string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if n != 4 {
		t.Errorf("剩下 %d 份内容", n)
	}
}
