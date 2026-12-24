package platform

import "testing"

func TestPathWithRestores(t *testing.T) {
	const dir = `C:\Tools\whodid`
	for _, old := range []string{``, `C:\a`, `C:\a;`, `C:\a;;C:\b`, `%USERPROFILE%\x;C:\b;`} {
		added, ok := pathWith(old, dir, true)
		if !ok {
			t.Errorf("%q 应当加入", old)
		}
		if _, again := pathWith(added, dir, true); again {
			t.Errorf("%q 重复加入", added)
		}
		if back, _ := pathWith(added, dir, false); back != old {
			t.Errorf("%q 加入再移除后变成 %q", old, back)
		}
	}
}
