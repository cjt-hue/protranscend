package main

import "strings"

const (
	markStart = " 开始"
	markEnd   = " 结束"
)

// markName 把 mark start X、mark end X 变成成对的标记名。
func markName(args []string) string {
	if len(args) > 1 {
		switch rest := strings.TrimSpace(strings.Join(args[1:], " ")); args[0] {
		case "start":
			return rest + markStart
		case "end":
			return rest + markEnd
		}
	}
	return strings.TrimSpace(strings.Join(args, " "))
}
