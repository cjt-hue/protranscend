package main

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestForAI(t *testing.T) {
	homes := []string{`C:\Users\Ann`, `C:\Users\ANN~1`}
	for in, want := range map[string]string{
		`新增 c:\users\ann\bin（在最前面）`:    `新增 %USERPROFILE%\bin（在最前面）`,
		`C:\Users\ANN~1\AppData\x.exe`: `%USERPROFILE%\AppData\x.exe`,
		`C:\Users\Anna\bin`:            `C:\Users\Anna\bin`,
		"位置 C:\\Users\\Ann":            `位置 %USERPROFILE%`,
	} {
		if got := forAI(in, homes); got != want {
			t.Errorf("%q → %q", in, got)
		}
	}
	if got := forAI(strings.Repeat("中", maxAnswer), nil); len(got) > maxAnswer+200 || !strings.Contains(got, "已省略") {
		t.Error("过长的内容应当截断", len(got))
	}
}

func TestQueryArgsAreNotOptions(t *testing.T) {
	// “--json”之类的内容必须被当作查询对象，而不是选项。
	if got := strings.Join(cliArgs("cmd", true, "--json"), " "); got != "cmd --all -- --json" {
		t.Error(got)
	}
}

func TestMCPTools(t *testing.T) {
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	go serveMCP(ctx, st)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if !strings.Contains(cs.InitializeResult().Instructions, "trace_command") {
		t.Error("应当告诉 AI 怎么使用")
	}
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 11 {
		t.Errorf("工具数量 %d", len(res.Tools))
	}
	for _, tool := range res.Tools {
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s 应标为只读", tool.Name)
		}
	}
	// 只读：没有任何工具能清空、安装或标记。
	for _, name := range []string{"purge", "install", "uninstall", "mark", "revert"} {
		if r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name}); err == nil && !r.IsError {
			t.Errorf("不应能调用 %s", name)
		}
	}
}
