package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIdentify(t *testing.T) {
	for _, c := range []struct {
		image, cmd, name string
		editor           bool
	}{
		{`C:\Users\u\.local\bin\claude.exe`, "", ClaudeCode, false},
		{`C:\Users\u\AppData\Local\AnthropicClaude\app-1\claude.exe`, "", "Claude 桌面版", false},
		{`C:\Program Files\nodejs\node.exe`, `node C:\Users\u\AppData\Roaming\npm/node_modules/@anthropic-ai/claude-code/cli.js`, ClaudeCode, false},
		{`C:\Program Files\nodejs\node.exe`, `node npm-cli.js install -g @anthropic-ai/claude-code`, "", false},
		{`C:\x\Cursor.exe`, "", "Cursor", true},
		{`C:\Windows\explorer.exe`, "", "", false},
	} {
		if n, e := Identify(c.image, c.cmd); n != c.name || e != c.editor {
			t.Errorf("%s %s → %q %v", c.image, c.cmd, n, e)
		}
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCommands(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".claude", "projects", "C--proj", "s1.jsonl"), `{"type":"user","message":{"role":"user","content":"hi"},"timestamp":"2026-12-24T10:00:00Z"}
{"type":"assistant","sessionId":"s1","cwd":"C:\\proj","timestamp":"2026-12-24T10:00:01Z","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"setx FOO topsecret1"}}]}}
{"type":"user","sessionId":"s1","timestamp":"2026-12-24T10:00:09Z","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
{"type":"assistant","sessionId":"s1","cwd":"C:\\proj","timestamp":"2026-12-24T10:01:00Z","message":{"content":[{"type":"tool_use","id":"t2","name":"Edit","input":{"file_path":"C:\\Users\\u\\.npmrc"}},{"type":"tool_use","id":"t3","name":"Read","input":{"file_path":"C:\\a"}}]}}
不是 JSON 的 "tool_use" 行
`)
	write(t, filepath.Join(home, ".codex", "sessions", "2026", "12", "24", "rollout-x.jsonl"), `{"timestamp":"2026-12-24T09:59:00Z","type":"session_meta","payload":{"id":"c1","cwd":"D:\\w"}}
{"timestamp":"2026-12-24T10:00:03Z","type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"command\":[\"pwsh\",\"-c\",\"npm i -g x\"]}","call_id":"k1"}}
{"timestamp":"2026-12-24T10:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"k1","output":"done"}}
{"timestamp":"2026-12-24T10:00:06Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"dir\"}","call_id":"k2"}}
`)
	write(t, filepath.Join(home, ".codex", "sessions", "2026", "12", "23", "rollout-y.jsonl"), `{"timestamp":"2026-12-24T09:59:00Z","type":"session_meta","payload":{"id":"c2","cwd":"D:\\w"}}
{"timestamp":"2026-12-24T10:02:00Z","type":"response_item","payload":{"type":"custom_tool_call","name":"apply_patch","call_id":"k3","input":"*** Begin Patch\n*** Update File: src/a.go\n@@\n*** Delete File: C:\\x\\b.go\n*** End Patch"}}
`)
	if !Active(home, time.Now().Add(-time.Minute)) || Active(home, time.Now().Add(time.Minute)) {
		t.Error("Active 判断有误")
	}
	got := Commands(home, time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC))
	if len(got) != 6 {
		t.Fatalf("%+v", got)
	}
	if got[4].File != `D:\w\src/a.go` || got[5].File != `C:\x\b.go` {
		t.Errorf("%+v", got[4:])
	}
	if c := got[0]; c.Agent != ClaudeCode || c.Session != "s1" || c.Project != `C:\proj` || c.End.Sub(c.Start) != 8*time.Second || strings.Contains(c.Text, "topsecret1") {
		t.Errorf("%+v", c)
	}
	if c := got[1]; c.Agent != Codex || c.Session != "c1" || c.Project != `D:\w` || c.Text != "pwsh -c npm i -g x" {
		t.Errorf("%+v", c)
	}
	if got[2].Text != "dir" || got[3].File != `C:\Users\u\.npmrc` {
		t.Errorf("%+v", got[2:])
	}
	if n := len(Commands(home, time.Now().Add(time.Hour))); n != 0 {
		t.Error("没有新内容的会话应跳过", n)
	}
}

// 较新版本的 Codex：命令包在 exec 脚本里，改文件另记一条 patch_apply_end。
func TestParseCodexExec(t *testing.T) {
	log := `{"timestamp":"2026-12-01T10:00:00Z","type":"session_meta","payload":{"id":"s1","cwd":"C:\\p"}}
{"timestamp":"2026-12-01T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"await tools.exec_command({cmd: \"setx FOO 1\"})"}}
{"timestamp":"2026-12-01T10:00:02Z","type":"event_msg","payload":{"type":"patch_apply_end","call_id":"c2","success":true,"changes":{"a.txt":{"content":"x"}}}}
{"timestamp":"2026-12-01T10:00:03Z","type":"event_msg","payload":{"type":"patch_apply_end","call_id":"c3","success":false,"changes":{"b.txt":{}}}}
{"timestamp":"2026-12-01T10:00:09Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[]}}
`
	got := parseCodex(strings.NewReader(log), "x")
	if len(got) != 2 || !strings.Contains(got[0].Text, "setx FOO") || got[0].End.Second() != 9 || got[1].File != `C:\p\a.txt` {
		t.Fatalf("%+v", got)
	}
}
