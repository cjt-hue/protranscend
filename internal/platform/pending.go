package platform

import "strings"

// pendingRenames 解析延迟替换的列表：两项一组，前面是现在的文件，后面是新位置，空的表示删除。
func pendingRenames(list []string) []string {
	clean := func(s string) string {
		s = strings.TrimPrefix(strings.TrimPrefix(s, "*1"), "!")
		return strings.TrimPrefix(s, `\??\`)
	}
	var out []string
	for i := 0; i+1 < len(list); i += 2 {
		from, to := clean(list[i]), clean(list[i+1])
		low := strings.ToLower(from)
		if from == "" || strings.Contains(low, `\temp\`) || strings.Contains(low, `\tmp\`) { // 临时文件无关紧要
			continue
		}
		if to == "" {
			out = append(out, "删除 "+from)
		} else {
			out = append(out, "用 "+from+" 替换 "+to)
		}
	}
	return out
}
