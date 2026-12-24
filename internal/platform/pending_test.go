package platform

import (
	"reflect"
	"testing"
)

func TestPendingRenames(t *testing.T) {
	got := pendingRenames([]string{`\??\C:\a\old.dll`, ``, `\??\C:\a\new.dll`, `!\??\C:\a\x.dll`, `\??\C:\Windows\Temp\t.tmp`, ``})
	want := []string{`删除 C:\a\old.dll`, `用 C:\a\new.dll 替换 C:\a\x.dll`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}
