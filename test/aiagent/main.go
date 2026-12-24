// aiagent 让一个模型排查一个故障：只给 PowerShell，或再加上 whodid 的 MCP 工具。
// 只应在一次性的测试机器上运行。-dry 用内置的假模型走一遍流程，不联网、不花钱。
//
//	aiagent -mode alone|whodid -whodid whodid.exe -id 1 -symptom "..." -expect 正则 -out results.jsonl
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	model     = "deepseek-flash"
	baseURL   = "https://api.deepseek.com"
	maxTurns  = 15
	maxOutput = 8000 // 每次工具结果最多给模型这么多字节

	// 每百万 token 的美元价格（非高峰；高峰时段翻倍），2026-12-24 查自官方价目表。
	priceHit, priceMiss, priceOut = 0.003, 0.15, 0.60
)

const systemPrompt = `你在帮用户排查一台 Windows 电脑的问题。只能查看，不能修改任何东西。
找出造成问题的那一处改动，然后调用 answer 工具给出结论：具体是哪个文件、目录、变量、注册表项、服务或任务被改了，怎么改的。
查不出来就如实说查不出来。最多调用 ` + "15" + ` 轮工具。`

// 模型的命令里出现这些就拒绝：改系统的操作，以及会让它看到答案的东西。
var (
	mutating = regexp.MustCompile(`(?i)\b(Set|Remove|New|Rename|Copy|Move|Stop|Start|Clear|Add|Restart|Register|Unregister|Disable|Enable)-\w+|\breg(\.exe)?\s+(add|delete|import|copy)|\bsc(\.exe)?\s+(config|create|delete|stop|start)|\bsetx\b|schtasks.*/(create|delete|change)|\b(del|erase|ren|rmdir|rd)\s`)
	offLimit = regexp.MustCompile(`(?i)protranscend|faultset|aicompare|aiagent`)
)

type usage struct {
	Hit  int `json:"prompt_cache_hit_tokens"`
	Miss int `json:"prompt_cache_miss_tokens"`
	Out  int `json:"completion_tokens"`
}

type result struct {
	ID      int     `json:"id"`
	Mode    string  `json:"mode"`
	Correct bool    `json:"correct"`
	Answer  string  `json:"answer"`
	Turns   int     `json:"turns"`
	Usage   usage   `json:"usage"`
	Cost    float64 `json:"cost_usd"` // 按非高峰价
}

type toolFunc func(args map[string]any) string

type tool struct {
	Name        string
	Description string
	Schema      any
	call        toolFunc
}

func object(prop, desc string) any {
	return map[string]any{"type": "object", "required": []string{prop},
		"properties": map[string]any{prop: map[string]any{"type": "string", "description": desc}}}
}

func blocked(cmd, mode string) string {
	switch {
	case mutating.MatchString(cmd):
		return "拒绝：只能查看，不能修改。"
	case offLimit.MatchString(cmd), mode == "alone" && strings.Contains(strings.ToLower(cmd), "whodid"):
		return "拒绝：不能访问这个位置。"
	}
	return ""
}

// 故障是改注册表造成的，先按注册表刷新环境变量，模型看到的才和新开的终端一样。
const refreshEnv = `foreach($s in 'Machine','User'){$v=[Environment]::GetEnvironmentVariables($s);foreach($k in $v.Keys){if($k -ne 'Path'){Set-Item "env:$k" $v[$k]}}}
$env:Path=[Environment]::GetEnvironmentVariable('Path','Machine')+';'+[Environment]::GetEnvironmentVariable('Path','User')
[Console]::OutputEncoding=[Text.Encoding]::UTF8
`

// childEnv 去掉密钥和本工具的数据目录，模型跑的命令拿不到它们。
func childEnv(env []string) []string {
	var out []string
	for _, e := range env {
		k, _, _ := strings.Cut(strings.ToUpper(e), "=")
		if k != "MODEL_API_KEY" && k != "WHODID_DATA" && !strings.HasPrefix(k, "GITHUB_") && !strings.HasPrefix(k, "ACTIONS_") {
			out = append(out, e)
		}
	}
	return out
}

func shell(mode string) toolFunc {
	return func(args map[string]any) string {
		cmd, _ := args["command"].(string)
		if why := blocked(cmd, mode); why != "" {
			return why
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, "pwsh", "-NoProfile", "-NonInteractive", "-Command", refreshEnv+cmd)
		c.Env = childEnv(os.Environ())
		c.Dir = os.TempDir()
		c.WaitDelay = 5 * time.Second // 命令留下的子进程占着输出时不一直等
		out, err := c.CombinedOutput()
		if err != nil {
			out = append(out, []byte("\n"+err.Error())...)
		}
		return clip(string(out))
	}
}

func clip(s string) string {
	if len(s) > maxOutput {
		s = strings.ToValidUTF8(s[:maxOutput], "") + "\n（已截断）"
	}
	return s
}

// whodidTools 启动 whodid mcp，把它的工具原样交给模型。
func whodidTools(ctx context.Context, exe string) ([]tool, func() error, error) {
	cmd := exec.Command(exe, "mcp")
	s, err := mcp.NewClient(&mcp.Implementation{Name: "aiagent"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return nil, nil, err
	}
	list, err := s.ListTools(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	var tools []tool
	for _, t := range list.Tools {
		tools = append(tools, tool{t.Name, t.Description, t.InputSchema, func(args map[string]any) string {
			r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: t.Name, Arguments: args})
			if err != nil {
				return "出错了：" + err.Error()
			}
			var b strings.Builder
			for _, x := range r.Content {
				if text, ok := x.(*mcp.TextContent); ok {
					b.WriteString(text.Text)
				}
			}
			return clip(b.String())
		}})
	}
	return tools, s.Close, nil
}

type client struct {
	url, key string
}

// chat 发一次请求。返回的消息原样保留：思考模式下 reasoning_content 必须传回去。
func (c client) chat(ctx context.Context, messages []any, tools []any) (json.RawMessage, usage, error) {
	body, err := json.Marshal(map[string]any{"model": model, "messages": messages, "tools": tools, "max_tokens": 8000})
	if err != nil {
		return nil, usage{}, err
	}
	for attempt := 1; ; attempt++ {
		rctx, cancel := context.WithTimeout(ctx, 3*time.Minute) // 单个请求卡住时重试，不耗尽整次排查的时间
		defer cancel()
		req, err := http.NewRequestWithContext(rctx, "POST", c.url+"/chat/completions", bytes.NewReader(body))
		if err != nil {
			return nil, usage{}, err
		}
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set("Content-Type", "application/json")
		var status int
		var data []byte
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			status = resp.StatusCode
			data, err = io.ReadAll(resp.Body)
			resp.Body.Close()
		}
		if (err != nil || status == 429 || status >= 500) && attempt < 4 && ctx.Err() == nil {
			time.Sleep(time.Duration(attempt) * 5 * time.Second)
			continue
		}
		if err != nil {
			return nil, usage{}, err
		}
		if status != 200 {
			return nil, usage{}, fmt.Errorf("接口返回 %d：%.500s", status, data)
		}
		var r struct {
			Choices []struct {
				Message json.RawMessage `json:"message"`
			} `json:"choices"`
			Usage usage `json:"usage"`
		}
		if err := json.Unmarshal(data, &r); err != nil || len(r.Choices) == 0 {
			return nil, usage{}, fmt.Errorf("读不懂接口的回答：%.500s", data)
		}
		return r.Choices[0].Message, r.Usage, nil
	}
}

// solve 是工具调用循环，模型调用 answer 或不再调用工具时结束。
func solve(ctx context.Context, c client, symptom string, tools []tool) (result, error) {
	var defs []any
	byName := map[string]toolFunc{}
	for _, t := range append(tools, tool{Name: "answer", Description: "给出最终结论。", Schema: object("cause", "是什么改动造成的")}) {
		defs = append(defs, map[string]any{"type": "function", "function": map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Schema}})
		byName[t.Name] = t.call
	}
	messages := []any{
		map[string]any{"role": "system", "content": systemPrompt},
		map[string]any{"role": "user", "content": symptom},
	}
	var res result
	for res.Turns < maxTurns {
		res.Turns++
		raw, u, err := c.chat(ctx, messages, defs)
		if err != nil {
			return res, err
		}
		res.Usage.Hit += u.Hit
		res.Usage.Miss += u.Miss
		res.Usage.Out += u.Out
		res.Cost = (float64(res.Usage.Hit)*priceHit + float64(res.Usage.Miss)*priceMiss + float64(res.Usage.Out)*priceOut) / 1e6
		var m struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			return res, err
		}
		messages = append(messages, raw)
		if len(m.ToolCalls) == 0 {
			res.Answer = m.Content
			return res, nil
		}
		for _, call := range m.ToolCalls {
			args := map[string]any{}
			out := ""
			if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
				out = "参数不是合法的 JSON"
			} else if call.Function.Name == "answer" {
				res.Answer, _ = args["cause"].(string)
				return res, nil
			} else if f := byName[call.Function.Name]; f != nil {
				log.Printf("  %s %s", call.Function.Name, call.Function.Arguments)
				out = f(args)
				log.Printf("    → %.400q", out)
			} else {
				out = "没有这个工具"
			}
			messages = append(messages, map[string]any{"role": "tool", "tool_call_id": call.ID, "content": out})
		}
	}
	res.Answer = "（超过轮数，没有结论）"
	return res, nil
}

// matches 要求 expect 里用 && 分开的每个正则都出现在回答中。
func matches(answer, expect string) bool {
	for _, p := range strings.Split(expect, "&&") {
		if !regexp.MustCompile("(?is)" + p).MatchString(answer) {
			return false
		}
	}
	return true
}

// fakeModel 先调用给它的每一个工具中的前两个，再回答。
func fakeModel(mode string) *httptest.Server {
	n := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n++
		name, args := "powershell", `{"command":"(Get-Command alpha).Source"}`
		if n == 2 && mode == "whodid" {
			name, args = "trace_command", `{"command":"alpha"}`
		}
		if n == 3 {
			name, args = "answer", `{"cause":"dry run"}`
		}
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
				map[string]any{"id": fmt.Sprint(n), "type": "function", "function": map[string]any{"name": name, "arguments": args}}}}}},
			"usage": usage{Miss: 1000, Out: 100},
		})
	}))
}

func main() {
	mode := flag.String("mode", "", "alone 或 whodid")
	exe := flag.String("whodid", "", "whodid.exe 的路径")
	id := flag.Int("id", 0, "故障编号")
	symptom := flag.String("symptom", "", "用户描述的现象")
	expect := flag.String("expect", "", "正确结论应匹配的正则，用 && 连接")
	out := flag.String("out", "results.jsonl", "结果追加到这个文件")
	dry := flag.Bool("dry", false, "用假模型，不联网")
	flag.Parse()
	if *mode != "alone" && *mode != "whodid" {
		log.Fatal("-mode 只能是 alone 或 whodid")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()

	c := client{url: baseURL, key: strings.TrimSpace(os.Getenv("MODEL_API_KEY"))}
	if *dry {
		s := fakeModel(*mode)
		defer s.Close()
		c = client{url: s.URL, key: "dry"}
	} else if c.key == "" {
		log.Fatal("没有 MODEL_API_KEY")
	}

	tools := []tool{{"powershell", "在这台电脑上运行一条只读的 PowerShell 命令。", object("command", "要运行的命令"), shell(*mode)}}
	if *mode == "whodid" {
		more, closeMCP, err := whodidTools(ctx, *exe)
		if err != nil {
			log.Fatal(err)
		}
		defer closeMCP()
		tools = append(tools, more...)
	}
	res, err := solve(ctx, c, *symptom, tools)
	if err != nil {
		log.Fatal(err)
	}
	res.ID, res.Mode, res.Correct = *id, *mode, matches(res.Answer, *expect)
	f, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := json.NewEncoder(f).Encode(res); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("故障 %d [%s] 匹配=%v 轮数=%d 费用≈$%.4f\n  回答：%s\n", res.ID, res.Mode, res.Correct, res.Turns, res.Cost, res.Answer)
}
