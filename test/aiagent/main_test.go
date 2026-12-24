package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSolve(t *testing.T) {
	var bodies []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		name, args := "look", `{"x":"1"}`
		if len(bodies) == 2 {
			name, args = "answer", `{"cause":"PATH 里多了 n1"}`
		}
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "reasoning_content": "想一想", "tool_calls": []any{
				map[string]any{"id": "a", "type": "function", "function": map[string]any{"name": name, "arguments": args}}}}}},
			"usage": map[string]any{"prompt_cache_miss_tokens": 1_000_000, "completion_tokens": 1_000_000},
		})
	}))
	defer s.Close()
	res, err := solve(context.Background(), client{url: s.URL}, "坏了", []tool{{"look", "", object("x", ""), func(map[string]any) string { return "看到了" }}})
	if err != nil || res.Turns != 2 || res.Cost != 1.5 || !matches(res.Answer, `PATH&&\bn1\b`) {
		t.Fatal(res, err)
	}
	if !strings.Contains(bodies[1], "reasoning_content") || !strings.Contains(bodies[1], "看到了") {
		t.Fatal(bodies[1])
	}
}

func TestBlocked(t *testing.T) {
	for _, c := range []string{`Remove-Item x`, `reg add HKCU\x`, `setx A 1`, `sc.exe delete s`, `del a.txt`, `type D:\a\protranscend\test\faultset.ps1`} {
		if blocked(c, "whodid") == "" {
			t.Error("应当拒绝", c)
		}
	}
	for _, c := range []string{`Get-Command alpha`, `reg query HKCU\Environment`, `sc.exe qc ghost2`, `schtasks /query /v`, `Get-ChildItem C:\x | Sort-Object LastWriteTime`} {
		if blocked(c, "alone") != "" {
			t.Error("不应拒绝", c)
		}
	}
	if blocked("whodid log", "alone") == "" {
		t.Error("单独排查时不能用 whodid")
	}
	if e := childEnv([]string{"MODEL_API_KEY=k", "PATH=p"}); len(e) != 1 {
		t.Error(e)
	}
}
