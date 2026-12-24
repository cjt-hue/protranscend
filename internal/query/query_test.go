package query

import (
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/store"
)

func TestParseTime(t *testing.T) {
	now := time.Date(2027, 1, 2, 15, 0, 0, 0, time.Local)
	mark := now.Add(-77 * time.Minute)
	for in, want := range map[string]time.Time{
		"3d": now.AddDate(0, 0, -3), "12h": now.Add(-12 * time.Hour), "2周": now.AddDate(0, 0, -14),
		"yesterday": time.Date(2027, 1, 1, 0, 0, 0, 0, time.Local), "今天": time.Date(2027, 1, 2, 0, 0, 0, 0, time.Local),
		"2026-12-24 20:30": time.Date(2026, 12, 24, 20, 30, 0, 0, time.Local),
		"12-30":            time.Date(2026, 12, 30, 0, 0, 0, 0, time.Local), "一切正常": mark,
	} {
		got, err := ParseTime(in, now, []store.Mark{{Name: "一切正常", At: mark}, {Name: "一切正常", At: now.AddDate(0, 0, -9)}})
		if err != nil || !got.Equal(want) {
			t.Errorf("%s -> %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "abc", "3x", "-3d"} {
		if _, err := ParseTime(in, now, nil); err == nil {
			t.Errorf("%q 应报错", in)
		}
	}
}

func TestDescribe(t *testing.T) {
	env := func(kv ...string) *model.Item {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return &model.Item{Attrs: m}
	}
	for _, c := range []struct {
		ch   model.Change
		want string
	}{
		{model.Change{Category: model.Env, Key: `user\PATH`, Kind: model.Modified, Old: env("name", "Path", "value", `C:\a;C:\b`), New: env("name", "Path", "value", `C:\b;C:\a;C:\c`)},
			`用户 PATH 新增 C:\c（在最后面）；目录顺序改变`},
		{model.Change{Category: model.Env, Key: `user\API_KEY`, Kind: model.Modified, Old: env("name", "API_KEY", "hash", "1"), New: env("name", "API_KEY", "hash", "2")},
			`用户环境变量 API_KEY 的值变了（内容不显示）`},
		{model.Change{Category: model.Env, Key: `system\PATH`, Kind: model.Modified, Old: env("name", "Path", "value", `%SystemRoot%`), New: env("name", "Path", "value", `%SystemRoot%`, "type", "REG_SZ")},
			`系统 PATH 的类型被改成 REG_SZ，其中的 %变量% 不再展开，对应目录全部失效`},
		{model.Change{Category: model.Env, Key: `system\PATH`, Kind: model.Modified, Old: env("name", "Path", "value", `C:\c;%H%\bin`, "expanded", `C:\c;C:\one\bin`), New: env("name", "Path", "value", `C:\c;%H%\bin`, "expanded", `C:\c;C:\two\bin`)},
			`系统 PATH 本身没有改，是它引用的变量变了；展开后新增 C:\two\bin（在最后面）；移除 C:\one\bin`},
		{model.Change{Category: model.Software, Kind: model.Modified, Old: env("name", "X", "version", "1"), New: env("name", "X", "version", "2")}, `更新软件 X，1 → 2`},
		{model.Change{Category: model.Assoc, Key: ".mp4", Kind: model.Modified, Old: env("app", "A"), New: env("app", "B")}, `.mp4 的默认打开方式 A → B`},
		{model.Change{Category: model.Autostart, Kind: model.Modified, Old: env("name", "X", "command", "c"), New: env("name", "X", "command", "c", "disabled", "1")}, `修改开机自启 X，已被禁用`},
	} {
		if got := Describe(&c.ch); got != c.want {
			t.Errorf("得到 %s\n应为 %s", got, c.want)
		}
	}
}
