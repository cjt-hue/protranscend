// fixture 把测试机上的一次故障现场导出成可以离线回放的样本，打印为一行 base64。
//
//	go run ./test/fixture 数据库 cmd|ext 名称 应指出的变化
//
// 只保留回放这个查询需要的内容，用户目录换成固定的名字。
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/store"
)

var userDir = regexp.MustCompile(`(?i)(users\\\\)(runneradmin|runner~1)`)

func keep(cat model.Category, key string, it *model.Item, query, name string) bool {
	switch cat {
	case model.Env:
		return it.Get("hash") == "" // 只有本来就保存原文的变量
	case model.PathExe:
		b := strings.ToLower(model.WinBase(key))
		return query == "cmd" && (b == name || strings.HasPrefix(b, name+"."))
	case model.Assoc:
		return query == "ext" && strings.EqualFold(key, name)
	case model.Setting:
		return strings.HasPrefix(key, `link\`)
	}
	return false
}

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "参数：数据库 cmd|ext 名称 应指出的变化")
		os.Exit(2)
	}
	query, name := os.Args[2], strings.ToLower(os.Args[3])
	s, err := store.Open(os.Args[1])
	check(err)
	defer s.Close()
	full, err := s.StateAt(time.Now().Add(time.Second))
	check(err)
	st := model.State{}
	for cat, items := range full {
		for k, it := range items {
			if keep(cat, k, it, query, name) {
				if st[cat] == nil {
					st[cat] = model.Items{}
				}
				st[cat][k] = it
			}
		}
	}
	all, err := s.Changes(time.Time{})
	check(err)
	var cs []*model.Change
	for _, c := range all {
		if keep(c.Category, c.Key, c.Current(), query, name) {
			cs = append(cs, c)
		}
	}
	b, err := json.Marshal(map[string]any{"query": query, "name": name, "expect": os.Args[4], "state": st, "changes": cs})
	check(err)
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	z.Write([]byte(userDir.ReplaceAllString(string(b), "${1}user")))
	check(z.Close())
	fmt.Println(base64.StdEncoding.EncodeToString(buf.Bytes()))
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
