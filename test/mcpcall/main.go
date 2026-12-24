// mcpcall 以 AI 客户端的身份启动 whodid mcp 并调用一个工具，用于测试。
//
//	go run ./test/mcpcall dist/whodid.exe trace_command command=git
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c := mcp.NewClient(&mcp.Implementation{Name: "mcpcall"}, nil)
	s, err := c.Connect(ctx, &mcp.CommandTransport{Command: exec.Command(os.Args[1], "mcp")}, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	args := map[string]any{}
	for _, a := range os.Args[3:] {
		k, v, _ := strings.Cut(a, "=")
		args[k] = v
	}
	r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: os.Args[2], Arguments: args})
	if err != nil {
		log.Fatal(err)
	}
	for _, x := range r.Content {
		if t, ok := x.(*mcp.TextContent); ok {
			fmt.Print(t.Text)
		}
	}
	if r.IsError {
		os.Exit(1)
	}
}
