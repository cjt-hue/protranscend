package report

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/health"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/resolve"
)

// 用一份示例记录生成页面：AI 把系统 PATH 覆盖掉，几个命令打不开。
func TestPage(t *testing.T) {
	now := time.Date(2026, 12, 24, 13, 0, 0, 0, time.Local)
	at := now.Add(-35 * time.Minute)
	dirs := map[string]string{`C:\Program Files\Git\cmd`: "git", `C:\Program Files\nodejs`: "node", `C:\Program Files\Python312`: "python", `C:\Windows\System32\OpenSSH`: "ssh"}
	oldPath := `C:\Windows\system32;C:\Windows;C:\Windows\System32\OpenSSH;C:\Program Files\Git\cmd;C:\Program Files\nodejs;C:\Program Files\Python312`
	env := func(v string) *model.Item {
		return &model.Item{Attrs: map[string]string{"name": "Path", "value": v, "type": "REG_EXPAND_SZ"}}
	}
	key := model.EnvKey(model.ScopeSystem, "PATH")
	state := model.State{model.Env: model.Items{key: env(`C:\tools\ffmpeg\bin`)}, model.PathExe: model.Items{}}
	changes := []*model.Change{{ID: 42, SnapID: 7, At: at, After: at.Add(-time.Second), Category: model.Env, Key: key, Kind: model.Modified, Old: env(oldPath), New: env(`C:\tools\ffmpeg\bin`)}}
	id := int64(43)
	for dir, name := range dirs {
		p := dir + `\` + name + `.exe`
		changes = append(changes, &model.Change{ID: id, SnapID: 7, At: at, After: at.Add(-time.Second), Category: model.PathExe,
			Key: resolve.ExeKey(dir, name+".exe"), Kind: model.Removed, Extra: map[string]string{"derived": "1"}, Old: &model.Item{Attrs: map[string]string{"path": p, "name": name + ".exe"}}})
		id++
	}
	res := &attribute.Result{Source: "pwsh.exe", Level: attribute.High, Evidence: []attribute.Evidence{{Text: "系统日志记录了写入 PATH 的进程是 pwsh.exe"}},
		Agent: &attribute.Agent{Name: "Claude Code", Session: "s", Level: attribute.High, Text: "这个 pwsh.exe 由 Claude Code 启动", Project: `C:\demo`}}
	d := &query.DB{Now: now, First: now.Add(-48 * time.Hour), State: state, Changes: changes, Results: map[int64]*attribute.Result{42: res}}
	v := Build(d, []health.Issue{{Title: "PATH 缺少 Windows 自带目录", Severity: health.Serious, Meaning: "系统命令找不到"}},
		[]*health.Problem{{Title: `<script>alert(1)</script> 崩溃`, Severity: health.Notice, Count: 3, Last: now.Add(-100 * time.Hour)}},
		func(string) bool { return true })

	if !strings.Contains(v.Headline, "git 等") || !strings.Contains(v.Headline, "是因为 Claude Code 改了 PATH") || v.Command != "whodid revert 42" {
		t.Fatalf("%q %v %q", v.Headline, v.Broken, v.Command)
	}
	var b bytes.Buffer
	if err := Write(&b, v); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	if strings.Contains(s, "<script>alert(1)") || !strings.Contains(s, "Claude Code") {
		t.Fatal("内容没有转义，或缺少来源")
	}
	if out := os.Getenv("WHODID_PAGE"); out != "" {
		os.WriteFile(out, b.Bytes(), 0o600)
	}
}
