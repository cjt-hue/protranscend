package alert

import (
	"strings"
	"testing"

	"github.com/cjt-hue/protranscend/internal/model"
)

func TestDanger(t *testing.T) {
	it := func(v, typ, state string) *model.Item {
		return &model.Item{Attrs: map[string]string{"value": v, "server": v, "type": typ, "state": state}}
	}
	mod := func(cat model.Category, key string, o, n *model.Item) *model.Change {
		return &model.Change{Category: cat, Key: key, Kind: model.Modified, Old: o, New: n}
	}
	no := func(string) bool { return false }
	yes := func(string) bool { return true }
	for _, x := range []struct {
		c    *model.Change
		live func(string) bool
		want bool
	}{
		{mod(model.Env, `user\PATH`, it("A;B;C;D", "", ""), it("X", "", "")), no, true},
		{mod(model.Env, `user\PATH`, it("A;B;C;D", "", ""), it("A;B;C;D;E", "", "")), no, false},
		{mod(model.Env, `user\PATH`, it("A;B;C;D", "", ""), it("A;B;C", "", "")), no, false}, // 卸载一个软件
		{mod(model.Env, `user\PATH`, it(strings.Repeat("x", 2000), "", ""), it(strings.Repeat("x", 1024), "", "")), no, true},
		{mod(model.Env, `user\PATH`, it("%A%", "REG_EXPAND_SZ", ""), it("%A%", "REG_SZ", "")), no, true},
		{mod(model.Setting, `proxy\user`, it("", "", "关闭"), it("127.0.0.1:7890", "", "开启")), no, true},
		{mod(model.Setting, `proxy\user`, it("", "", "关闭"), it("127.0.0.1:7890", "", "开启")), yes, false},
		{mod(model.Setting, `execpolicy\user`, it("", "", ""), it("Bypass", "", "")), no, true},
		{mod(model.Security, `uac`, it("开启", "", ""), it("关闭", "", "")), no, true},
	} {
		if got := Danger(x.c, x.live) != ""; got != x.want {
			t.Errorf("%s %v → %v", x.c.Key, x.c.New.Attrs, got)
		}
	}
}
