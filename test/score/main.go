// score 统计“同时安装两个软件”实验中来源判断的准确率。
//
//	go run ./test/score single.json pair.json
//
// 标准答案来自单独安装：某条变化只在安装甲时出现，它就属于甲。
// 判断出的来源如果是甲登记的软件名或甲的安装包，就算正确。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/resolve"
)

type round struct {
	Names   []string      `json:"names"`
	Files   []string      `json:"files"`
	Entries []query.Entry `json:"entries"`
}

func load(path string) []round {
	b, err := os.ReadFile(path)
	if err == nil {
		var r []round
		if err = json.Unmarshal([]byte(strings.TrimPrefix(string(b), "\ufeff")), &r); err == nil {
			return r
		}
	}
	fmt.Fprintln(os.Stderr, path, err)
	os.Exit(1)
	return nil
}

// facts 把一条变化拆成可以跨机器比较的事实；PATH 按增减的目录拆开。
func facts(c *model.Change) []string {
	if c.Derived() {
		return nil
	}
	if c.Category == model.Env && strings.HasSuffix(c.Key, `\PATH`) {
		add, del, _ := resolve.PathDelta(c.Old.Get("value"), c.New.Get("value"))
		var out []string
		for _, d := range append(add, del...) {
			out = append(out, c.Key+" "+model.NormDir(d))
		}
		return out
	}
	return []string{string(c.Category) + " " + strings.ToLower(c.Key)}
}

func main() {
	single, pair := load(os.Args[1]), load(os.Args[2])
	owners := map[string]map[string]bool{} // 事实 → 哪些软件单独安装时出现过
	labels := map[string][]string{}        // 软件 → 可接受的来源名称
	for _, r := range single {
		name := "（空闲）"
		if len(r.Names) > 0 {
			name = r.Names[0]
			labels[name] = append(labels[name], strings.ToLower(r.Files[0]))
		}
		for _, e := range r.Entries {
			fmt.Printf("单独  %-16s %-9s %-60.60s %s 附带=%v\n", name, e.Change.Category, e.Change.Key, e.Text, e.Change.Derived())
			for _, f := range facts(e.Change) {
				if owners[f] == nil {
					owners[f] = map[string]bool{}
				}
				owners[f][name] = true
			}
			if e.Change.Category == model.Software && e.Change.New != nil {
				labels[name] = append(labels[name], strings.ToLower(e.Change.New.Get("name")))
			}
		}
	}
	type tally struct{ right, wrong, unknown, base int }
	per := map[model.Category]*tally{}
	var all, high tally
	mixed, noTruth := 0, 0
	for _, r := range pair {
		if len(r.Names) < 2 {
			continue
		}
		for _, e := range r.Entries {
			fs := facts(e.Change)
			if len(fs) == 0 {
				continue
			}
			truth := map[string]bool{}
			for _, f := range fs {
				for o := range owners[f] {
					truth[o] = true
				}
			}
			who := ""
			for _, n := range r.Names {
				if truth[n] {
					who = n
				}
			}
			if len(truth) != 1 || who == "" {
				if truth[r.Names[0]] && truth[r.Names[1]] {
					mixed++
				} else {
					noTruth++
				}
				fmt.Printf("不计  %-9s %-60.60s %v\n", e.Change.Category, e.Change.Key, keys(truth))
				continue
			}
			t := per[e.Change.Category]
			if t == nil {
				t = &tally{}
				per[e.Change.Category] = t
			}
			// 对照方法：只看时间，一律归给最后启动的安装程序。
			if who == r.Names[1] {
				t.base++
				all.base++
			}
			res := e.Result
			switch {
			case res == nil || res.Level == attribute.Unknown:
				t.unknown++
				all.unknown++
				fmt.Printf("不确定 %-9s %-60.60s 应为 %s\n", e.Change.Category, e.Change.Key, who)
			case match(res, labels[who]):
				fmt.Printf("正确  %-9s %-60.60s %s（%v）\n", e.Change.Category, e.Change.Key, res.Source, res.Level)
				t.right++
				all.right++
				if res.Level == attribute.High {
					high.right++
				}
			default:
				t.wrong++
				all.wrong++
				if res.Level == attribute.High {
					high.wrong++
				}
				fmt.Printf("错误  %-9s %-60.60s 应为 %s，判断为 %s（%v）%s\n", e.Change.Category, e.Change.Key, who, res.Source, res.Level, evidence(res))
			}
		}
	}
	fmt.Println("\n类别       条数  正确  错误  不确定  对照正确")
	row := func(name string, t tally) {
		fmt.Printf("%-10s %4d  %4d  %4d  %6d  %8d\n", name, t.right+t.wrong+t.unknown, t.right, t.wrong, t.unknown, t.base)
	}
	for _, c := range model.AllCategories {
		if t := per[c]; t != nil {
			row(string(c), *t)
		}
	}
	if t := per[model.Software]; t != nil { // 软件条目本身写着名字，不算本事，单独看其余类别
		row("除软件外", tally{all.right - t.right, all.wrong - t.wrong, all.unknown - t.unknown, all.base - t.base})
	}
	row("合计", all)
	fmt.Printf("可信度为高的：正确 %d，错误 %d\n", high.right, high.wrong)
	fmt.Printf("不计入：两个软件都会造成的 %d 条，没有标准答案的 %d 条\n", mixed, noTruth)
}

func match(r *attribute.Result, labels []string) bool {
	s := strings.ToLower(r.Source)
	if s == "" {
		return false
	}
	for _, l := range labels {
		if l != "" && (s == l || strings.Contains(s, l) || strings.Contains(l, s)) {
			return true
		}
	}
	return false
}

func evidence(r *attribute.Result) string {
	var out []string
	for _, e := range r.Evidence {
		out = append(out, e.Text)
	}
	return strings.Join(out, "；")
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
