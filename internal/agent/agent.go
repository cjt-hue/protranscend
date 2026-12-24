// Package agent 识别 AI 编程工具，并从它们留在本机的会话记录里读出执行过的命令。
package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/redact"
)

const (
	ClaudeCode = "Claude Code"
	Codex      = "Codex"
)

// 单独运行的 AI 工具：由它启动的进程，都是它（或用户通过它）执行的。
var tools = map[string]string{
	"claude.exe": ClaudeCode, "codex.exe": Codex, "copilot.exe": "GitHub Copilot CLI", "opencode.exe": "OpenCode",
	"aider.exe": "Aider", "goose.exe": "Goose", "amp.exe": "Amp", "gemini.exe": "Gemini CLI",
}

// 带 AI 的编辑器：里面的终端既可能是 AI 在用，也可能是用户自己在用。
var editors = map[string]string{
	"cursor.exe": "Cursor", "windsurf.exe": "Windsurf", "trae.exe": "Trae", "kiro.exe": "Kiro", "antigravity.exe": "Antigravity",
	"trae cn.exe": "Trae",
}

// 用 Node.js 或 Python 运行的 AI 工具，只能从命令行认出来。
var scripts = []struct{ part, name string }{
	{`@anthropic-ai\claude-code`, ClaudeCode}, {`@openai\codex`, Codex}, {`@google\gemini-cli`, "Gemini CLI"},
	{`@github\copilot`, "GitHub Copilot CLI"}, {`opencode-ai`, "OpenCode"}, {`aider-chat`, "Aider"}, {`@sourcegraph\amp`, "Amp"},
}

// Identify 判断一个进程是不是 AI 工具。editor 为 true 时，无法区分是 AI 还是用户在操作。
func Identify(image, command string) (name string, editor bool) {
	base := strings.ToLower(model.WinBase(image))
	low := strings.ToLower(image)
	if base == "claude.exe" && (strings.Contains(low, `\anthropicclaude\`) || strings.Contains(low, `\windowsapps\claude`)) {
		return "Claude 桌面版", false
	}
	if n := tools[base]; n != "" {
		return n, false
	}
	if n := editors[base]; n != "" {
		return n, true
	}
	if base == "node.exe" || base == "bun.exe" || base == "python.exe" {
		cmd := strings.ReplaceAll(strings.ToLower(command), "/", `\`)
		for _, s := range scripts {
			// 安装或更新这些工具本身时，命令行里也会出现名字；真正运行时出现的是它的安装目录。
			if strings.Contains(cmd, `node_modules\`+s.part+`\`) || strings.Contains(cmd, `\scripts\`+strings.TrimSuffix(s.part, "-chat")) {
				return s.name, false
			}
		}
	}
	return "", false
}

// Command 是 AI 执行的一条命令，或对一个文件的修改。
type Command struct {
	Agent   string
	Session string
	Project string // 会话所在的文件夹
	Start   time.Time
	End     time.Time // 执行完的时间；没有记录时等于 Start
	Text    string    // 已脱敏
	File    string    // 直接修改的文件
	call    string
}

// 单个会话文件只读最后这么多；更早的内容不会和刚发生的变化有关。
const maxTail = 32 << 20

// Commands 读取 since 之后 AI 执行过的命令，按时间排序。没有安装这些工具时返回空。
func Commands(home string, since time.Time) []Command {
	var out []Command
	read := func(root string, parse func(io.Reader, string) []Command) {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() || filepath.Ext(p) != ".jsonl" {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.ModTime().Before(since) {
				return nil
			}
			f, err := os.Open(p)
			if err != nil {
				return nil
			}
			defer f.Close()
			head := ""
			if info.Size() > maxTail {
				head, _ = bufio.NewReader(f).ReadString('\n') // 第一行写着会话信息
				f.Seek(-maxTail, io.SeekEnd)
			}
			for _, c := range parse(io.MultiReader(strings.NewReader(head), f), strings.TrimSuffix(filepath.Base(p), ".jsonl")) {
				if !c.End.Before(since) {
					out = append(out, c)
				}
			}
			return nil
		})
	}
	read(filepath.Join(home, ".claude", "projects"), parseClaude)
	read(filepath.Join(home, ".codex", "sessions"), parseCodex)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

// Active 判断最近一段时间有没有会话记录在更新。用 Node.js 运行的 AI 工具只看进程名认不出来，靠这个补上。
func Active(home string, since time.Time) bool {
	found := false
	for _, root := range []string{filepath.Join(home, ".claude", "projects"), filepath.Join(home, ".codex", "sessions")} {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(p) != ".jsonl" {
				return nil
			}
			if info, err := d.Info(); err == nil && info.ModTime().After(since) {
				found = true
				return fs.SkipAll
			}
			return nil
		})
	}
	return found
}

// lines 逐行读取，跳过不含 want 中任何一个词的行，以免解析大段无关内容。
func lines(r io.Reader, want [][]byte, f func([]byte)) {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		for _, w := range want {
			if bytes.Contains(line, w) {
				f(line)
				break
			}
		}
		if err != nil {
			return
		}
	}
}

func parseClaude(r io.Reader, session string) []Command {
	var out []Command
	open := map[string]int{}
	lines(r, [][]byte{[]byte(`"tool_use"`), []byte(`"tool_result"`)}, func(line []byte) {
		var l struct {
			Timestamp time.Time `json:"timestamp"`
			SessionID string    `json:"sessionId"`
			Cwd       string    `json:"cwd"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &l) != nil {
			return
		}
		var parts []struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			ToolUseID string `json:"tool_use_id"`
			Input     struct {
				Command  string `json:"command"`
				FilePath string `json:"file_path"`
			} `json:"input"`
			Name string `json:"name"`
		}
		if json.Unmarshal(l.Message.Content, &parts) != nil {
			return // 普通文字消息
		}
		if l.SessionID != "" {
			session = l.SessionID
		}
		for _, p := range parts {
			switch p.Type {
			case "tool_result":
				if i, ok := open[p.ToolUseID]; ok {
					out[i].End = l.Timestamp
				}
			case "tool_use":
				c := Command{Agent: ClaudeCode, Session: session, Project: l.Cwd, Start: l.Timestamp, End: l.Timestamp}
				switch {
				case p.Input.Command != "":
					c.Text = redact.Script(p.Input.Command)
				case p.Input.FilePath != "" && p.Name != "Read":
					c.File, c.Text = p.Input.FilePath, "修改文件 "+p.Input.FilePath
				default:
					continue
				}
				open[p.ID] = len(out)
				out = append(out, c)
			}
		}
	})
	return out
}

var rePatch = regexp.MustCompile(`(?m)^\*\*\* (?:Add File|Update File|Delete File|Move to): (.+)$`)

func parseCodex(r io.Reader, session string) []Command {
	var out []Command
	project := ""
	open := map[string]int{}
	edited := map[string]bool{} // 同一次修改可能记两遍（调用和结果各一条）
	edit := func(f, call string, at time.Time) {
		if !model.WinAbs(f) {
			f = strings.TrimRight(project, `\/`) + `\` + f
		}
		if edited[call+"\n"+f] {
			return
		}
		edited[call+"\n"+f] = true
		out = append(out, Command{Agent: Codex, Session: session, Project: project, Start: at, End: at, File: f, Text: "修改文件 " + f, call: call})
	}
	want := [][]byte{[]byte(`"session_meta"`), []byte(`_call`), []byte(`"patch_apply_end"`)}
	lines(r, want, func(line []byte) {
		var l struct {
			Timestamp time.Time `json:"timestamp"`
			Type      string    `json:"type"`
			Payload   struct {
				Type      string `json:"type"`
				ID        string `json:"id"`
				Cwd       string `json:"cwd"`
				CallID    string `json:"call_id"`
				Arguments string `json:"arguments"`
				Input     string `json:"input"`
				Name      string `json:"name"`
				Success   *bool  `json:"success"`
				// patch_apply_end：改了哪些文件
				Changes map[string]json.RawMessage `json:"changes"`
				Action  struct {
					Command []string `json:"command"`
				} `json:"action"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &l) != nil {
			return
		}
		p := l.Payload
		text := ""
		switch {
		case l.Type == "session_meta":
			project = p.Cwd
			if p.ID != "" {
				session = p.ID
			}
			return
		case p.Type == "function_call_output" || p.Type == "local_shell_call_output":
			if i, ok := open[p.CallID]; ok {
				out[i].End = l.Timestamp
			}
			return
		case p.Type == "custom_tool_call_output":
			for i := range out {
				if out[i].call != "" && out[i].call == p.CallID {
					out[i].End = l.Timestamp
				}
			}
			return
		case p.Type == "custom_tool_call":
			if p.Name == "exec" { // 较新版本把命令写在一段脚本里执行，整段记下来
				out = append(out, Command{Agent: Codex, Session: session, Project: project, Start: l.Timestamp, End: l.Timestamp, Text: redact.Script(p.Input), call: p.CallID})
				return
			}
			for _, m := range rePatch.FindAllStringSubmatch(p.Input, -1) { // apply_patch：一次可以改多个文件
				edit(strings.TrimSpace(m[1]), p.CallID, l.Timestamp)
			}
			return
		case p.Type == "patch_apply_end":
			if p.Success == nil || *p.Success {
				for f := range p.Changes {
					edit(f, p.CallID, l.Timestamp)
				}
			}
			return
		case p.Type == "local_shell_call":
			text = strings.Join(p.Action.Command, " ")
		case p.Type == "function_call":
			var a struct {
				Command json.RawMessage `json:"command"` // 不同版本里是字符串或数组
				Cmd     string          `json:"cmd"`
			}
			if json.Unmarshal([]byte(p.Arguments), &a) != nil {
				return
			}
			var list []string
			if text = a.Cmd; text == "" && json.Unmarshal(a.Command, &text) != nil && json.Unmarshal(a.Command, &list) == nil {
				text = strings.Join(list, " ")
			}
		}
		if text == "" {
			return
		}
		open[p.CallID] = len(out)
		out = append(out, Command{Agent: Codex, Session: session, Project: project, Start: l.Timestamp, End: l.Timestamp, Text: redact.Script(text)})
	})
	return out
}
