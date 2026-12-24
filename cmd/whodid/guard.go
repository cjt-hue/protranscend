package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cjt-hue/protranscend/internal/agent"
	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/files"
	"github.com/cjt-hue/protranscend/internal/platform"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/store"
)

// point 是由 whodid 建立的一个系统还原点。
type point struct {
	Seq int
	At  time.Time
}

func points(s *store.Store) ([]point, error) {
	v, err := s.Meta("points")
	if err != nil || v == "" {
		return nil, err
	}
	var out []point
	return out, json.Unmarshal([]byte(v), &out)
}

// makePoint 建一个还原点并记下来；24 小时内已有时记下已有的那个。
func makePoint(s *store.Store) (created bool, at time.Time, err error) {
	seq, at, err := platform.CreatePoint("whodid")
	if err != nil {
		return false, at, errors.Join(err, s.SetMeta("points:error", err.Error()))
	}
	list, err := points(s)
	if err != nil {
		return false, at, err
	}
	if len(list) == 0 || !list[len(list)-1].At.Equal(at) {
		list = append(list, point{seq, at})
	}
	b, _ := json.Marshal(list[max(0, len(list)-30):])
	return seq != 0, at, errors.Join(s.SetMeta("points", string(b)), s.SetMeta("points:error", ""))
}

func (a *app) point() error {
	return a.withStore(func(s *store.Store, _ engine.System) error {
		if len(a.args) == 1 && (a.args[0] == "on" || a.args[0] == "off") {
			v := ""
			if a.args[0] == "off" {
				v = "off"
			}
			if err := s.SetMeta("points:auto", v); err != nil {
				return err
			}
			a.say(map[string]string{"": "已开启：增强模式下，AI 工具启动时会先建还原点", "off": "已关闭自动建还原点"}[v])
			return nil
		}
		if len(a.args) > 0 {
			return errors.New("用法：whodid point，或 whodid point on、whodid point off")
		}
		created, at, err := makePoint(s)
		if err != nil {
			return err
		}
		if created {
			a.say("已建立系统还原点。需要整体退回时，运行 rstrui.exe 选择它")
		} else {
			a.say("Windows 在 24 小时内只建一个还原点，可以使用已有的：" + query.Clock(at, time.Now()))
		}
		return nil
	})
}

// guard 在后台留意 AI 工具：它一启动就先备份受保护的文件夹并建还原点，它工作期间每分钟备份一次。
func guard(ctx context.Context, s *store.Store, sys engine.System, logf io.Writer) {
	const step = 5 * time.Second
	home, _ := os.UserHomeDir()
	k := files.New(s)
	last := map[string]string{}
	log := func(format string, v ...any) {
		fmt.Fprintf(logf, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, v...))
	}
	lastErr := ""
	scan := func() {
		n, err := k.Scan()
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if msg != "" && msg != lastErr {
			log("备份文件夹：%s", msg)
		}
		lastErr = msg
		if n > 0 {
			log("备份了 %d 个有变化的文件", n)
		}
	}
	var scanned, cleaned, tried time.Time
	var wasActive bool
	for {
		now := time.Now()
		cur, err := platform.Agents()
		if err != nil {
			cur = last
		}
		started := ""
		for key, name := range cur {
			if _, ok := last[key]; !ok {
				started = name
			}
		}
		last = cur
		active := len(cur) > 0 || agent.Active(home, now.Add(-2*time.Minute))
		if active && !wasActive && started == "" {
			started = "AI 工具"
		}
		wasActive = active
		if started != "" || now.Sub(scanned) > 10*time.Minute || active && now.Sub(scanned) > time.Minute {
			scan()
			scanned = time.Now()
		}
		// Windows 每 24 小时只建一个还原点，更频繁地尝试没有意义。
		if off, _ := s.Meta("points:auto"); started != "" && off == "" && sys.Elevated() && now.Sub(tried) > time.Hour {
			tried = now
			if created, at, err := makePoint(s); err != nil {
				log("%s 启动，没能建还原点：%v", started, err)
			} else if created {
				log("%s 启动，已建立还原点", started)
			} else {
				log("%s 启动，沿用 %s 的还原点", started, at.Local().Format("01-02 15:04"))
			}
		}
		if now.Sub(cleaned) > 24*time.Hour {
			cleaned = now
			if err := k.Clean(); err != nil {
				log("清理旧备份：%v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(step):
		}
	}
}

func (a *app) protect(remove bool, p prompter) error {
	return a.withStore(func(s *store.Store, _ engine.System) error {
		k := files.New(s)
		if len(a.args) == 0 && !remove {
			list, err := s.Folders()
			if err != nil {
				return err
			}
			if len(list) == 0 {
				a.say("还没有保护任何文件夹。用 whodid protect <文件夹> 添加，AI 改坏或删掉里面的文件后可以恢复")
				return nil
			}
			for _, f := range list {
				a.say(f)
			}
			a.say(fmt.Sprintf("备份占用 %.1f MB，历史保留 30 天", float64(k.Size())/(1<<20)))
			return nil
		}
		if len(a.args) != 1 {
			return errors.New("需要写明一个文件夹；路径里有空格时要加引号")
		}
		if remove {
			dir, err := filepath.Abs(a.args[0])
			if err != nil {
				return err
			}
			list, err := s.Folders()
			if err != nil {
				return err
			}
			for _, f := range list {
				if strings.EqualFold(f, dir) {
					if err := p.allowed(); err != nil {
						return err
					}
					if p.ask("不再保护 "+f+"，它的历史版本也会删除，不能恢复；文件夹本身不受影响。输入 yes 继续：") != "yes" {
						a.say("已取消")
						return nil
					}
					if err := s.RemoveFolder(f); err != nil {
						return err
					}
					a.say("已停止保护 " + f)
					return k.Clean()
				}
			}
			return errors.New("这个文件夹没有受保护，用 whodid protect 查看列表")
		}
		n, size, skipped, err := k.Add(a.args[0])
		if err != nil {
			return err
		}
		a.say(fmt.Sprintf("已备份 %d 个文件，共 %.1f MB。.git、node_modules 等可以重新生成的文件夹不备份", n, float64(size)/(1<<20)))
		for i, x := range skipped {
			if i == 10 {
				a.say(fmt.Sprintf("  还有 %d 个", len(skipped)-10))
				break
			}
			a.say("  没有备份 " + x.Path + "：" + x.Why)
		}
		if !platform.WatchRunning() {
			a.say("后台记录没有运行，之后只有手动执行 whodid files 时才会备份。运行 whodid install 可以让它自动进行")
		}
		return nil
	})
}

// fileSessions 先扫描一次，再把变化归到各次会话。
func fileSessions(s *store.Store, sys engine.System, since time.Time) ([]*files.Session, []files.Entry, error) {
	if _, err := files.New(s).Scan(); err != nil {
		return nil, nil, err
	}
	changes, err := s.FileChanges(since)
	if err != nil {
		return nil, nil, err
	}
	var cmds []agent.Command
	if sys.Commands != nil && len(changes) > 0 {
		cmds = sys.Commands(changes[0].After.Add(-time.Minute))
	}
	list, other := files.Group(changes, cmds)
	return list, other, nil
}

func fileVerb(c store.FileChange) string {
	switch {
	case c.Old == nil:
		return "新建"
	case c.New == nil:
		return "删除"
	}
	return "修改"
}

func (a *app) files(since time.Time) error {
	return a.withStore(func(s *store.Store, sys engine.System) error {
		folders, err := s.Folders()
		if err != nil {
			return err
		}
		if len(folders) == 0 {
			return errors.New("还没有保护任何文件夹，先运行 whodid protect <文件夹>")
		}
		list, other, err := fileSessions(s, sys, since)
		if err != nil {
			return err
		}
		return a.print(map[string]any{"sessions": list, "other": other}, func() string {
			var b strings.Builder
			now := time.Now()
			show := func(es []files.Entry) {
				for i, e := range es {
					if i == 30 && !a.all {
						fmt.Fprintf(&b, "  还有 %d 个，加 --all 查看\n", len(es)-30)
						break
					}
					c := e.Change
					fmt.Fprintf(&b, "  F%d %s  %s %s", c.ID, query.Clock(c.When(), now), fileVerb(c), c.Path)
					if e.Text != "" {
						fmt.Fprintf(&b, "\n      %s（可信度：%s）", e.Text, e.Level.Label())
					}
					if e.Command != "" {
						fmt.Fprintf(&b, "\n      执行的命令：%s", e.Command)
					}
					b.WriteByte('\n')
				}
			}
			for _, x := range list {
				fmt.Fprintf(&b, "%s 会话 %s，在 %s（%s，%d 处变化）\n", x.Agent, x.Short(), x.Project, query.Clock(x.First, now), len(x.Entries))
				show(x.Entries)
				if len(x.Sure()) > 0 {
					fmt.Fprintf(&b, "  全部恢复：whodid restore %s；只恢复一个：whodid restore F编号\n", x.Short())
				}
				b.WriteByte('\n')
			}
			if len(other) > 0 {
				b.WriteString("看不出和 AI 有关的变化：\n")
				show(other)
			}
			if b.Len() == 0 {
				return "这段时间受保护的文件夹没有变化\n"
			}
			return b.String()
		})
	})
}

// restore 恢复一次会话改过的全部文件，或其中几个。
func (a *app) restore(p prompter) error {
	if len(a.args) == 0 {
		return errors.New("需要会话编号或文件变化编号，可以用 whodid files 查看")
	}
	if err := p.allowed(); err != nil {
		return err
	}
	return a.withStore(func(s *store.Store, sys engine.System) error {
		sessions, other, err := fileSessions(s, sys, time.Now().Add(-files.Keep))
		if err != nil {
			return err
		}
		byID := map[int64]store.FileChange{}
		for _, e := range other {
			byID[e.Change.ID] = e.Change
		}
		unsure := 0
		chosen := map[int64]store.FileChange{}
		for _, x := range sessions {
			for _, e := range x.Entries {
				byID[e.Change.ID] = e.Change
			}
		}
		for _, arg := range a.args {
			if n, err := strconv.ParseInt(strings.TrimLeft(arg, "Ff"), 10, 64); err == nil && (arg[0] == 'F' || arg[0] == 'f') {
				c, ok := byID[n]
				if !ok {
					return fmt.Errorf("没有编号为 %s 的文件变化", arg)
				}
				chosen[n] = c
				continue
			}
			var match *files.Session
			for _, x := range sessions {
				if len(arg) >= 4 && strings.HasPrefix(x.ID, arg) {
					if match != nil {
						return fmt.Errorf("有几次会话的编号都以 %s 开头，请多写几位", arg)
					}
					match = x
				}
			}
			if match == nil {
				return fmt.Errorf("没有找到会话 %s", arg)
			}
			for _, c := range match.Sure() {
				chosen[c.ID] = c
			}
			for _, e := range match.Entries {
				if e.Level == attribute.Unknown {
					unsure++
				}
			}
		}
		var list []store.FileChange
		for _, c := range chosen {
			list = append(list, c)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		all, err := s.FileChanges(time.Now().Add(-files.Keep))
		if err != nil {
			return err
		}
		later := func(c store.FileChange) bool {
			for _, o := range all {
				if o.ID > c.ID && o.Path == c.Path {
					return true
				}
			}
			return false
		}
		k := files.New(s)
		var ready []files.Step
		for _, st := range files.Plan(list, later) {
			switch {
			case st.Err != nil:
				fmt.Fprintf(a.out, "  %s\n      不能恢复：%v\n", st.Path, st.Err)
				continue
			case st.Before == nil:
				fmt.Fprintf(a.out, "  移除 %s（它是新建的；内容仍有备份）\n", st.Path)
			case st.Now == nil:
				fmt.Fprintf(a.out, "  找回 %s（%d 字节）\n", st.Path, st.Before.Size)
			default:
				fmt.Fprintf(a.out, "  改回 %s%s\n", st.Path, lineCount(k, st))
			}
			ready = append(ready, st)
		}
		if unsure > 0 {
			fmt.Fprintf(a.out, "另有 %d 处不能确定是不是这次会话造成的，没有包括在内；需要时用 F 编号单独恢复\n", unsure)
		}
		if len(ready) == 0 {
			return errors.New("没有可以恢复的文件")
		}
		if p.ask(fmt.Sprintf("\n确认恢复以上 %d 个文件？输入 yes 继续：", len(ready))) != "yes" {
			a.say("已取消，没有改动任何文件")
			return nil
		}
		if err := s.SetMeta("files:reverting", "1"); err != nil {
			return err
		}
		defer s.SetMeta("files:reverting", "")
		failed := 0
		for _, st := range ready {
			if h, err := files.Hash(st.Path); err != nil || st.Now == nil && h != "" || st.Now != nil && h != st.Now.Hash {
				failed++
				fmt.Fprintf(a.out, "跳过 %s：确认期间它又变了\n", st.Path)
				continue
			}
			if err := k.Apply(st); err != nil {
				failed++
				fmt.Fprintf(a.out, "失败 %s：%v\n", st.Path, platform.ExplainBusy(err, st.Path))
			}
		}
		if _, err := k.Scan(); err != nil {
			return err
		}
		a.say(fmt.Sprintf("恢复了 %d 个文件", len(ready)-failed))
		if failed > 0 {
			return fmt.Errorf("%d 个文件没有恢复", failed)
		}
		return nil
	})
}

// lineCount 说明恢复会增减多少行；不是文字文件时为空。
func lineCount(k *files.Keeper, st files.Step) string {
	old, err1 := k.Text(st.Before.Hash, 1<<20)
	now, err2 := k.Text(st.Now.Hash, 1<<20)
	if err1 != nil || err2 != nil || !utf8.Valid(old) || !utf8.Valid(now) || strings.ContainsRune(string(old), 0) {
		return ""
	}
	add, del := 0, 0
	for _, l := range query.DiffLines(string(now), string(old)) {
		if strings.HasPrefix(l, "+") {
			add++
		} else if strings.HasPrefix(l, "-") {
			del++
		} else {
			return "（几乎全部不同）"
		}
	}
	return fmt.Sprintf("（找回 %d 行，去掉 %d 行）", add, del)
}

// addExtras 给 AI 改动清单补上还原点和文件数量。
func addExtras(s *store.Store, sys engine.System, ans *query.AIAnswer, since time.Time) error {
	ps, err := points(s)
	if err != nil {
		return err
	}
	folders, err := s.Folders()
	if err != nil {
		return err
	}
	var fs []*files.Session
	if len(folders) > 0 {
		if fs, _, err = fileSessions(s, sys, since); err != nil {
			return err
		}
	}
	for _, x := range ans.Sessions {
		for _, p := range ps {
			if p.At.Before(x.First) {
				x.Point = p.At
			}
		}
	}
next:
	for _, f := range fs {
		n := len(f.Sure())
		if n == 0 {
			continue
		}
		for _, x := range ans.Sessions {
			if x.ID == f.Agent+":"+f.ID {
				x.Files = n
				continue next
			}
		}
		ans.Sessions = append(ans.Sessions, &query.Session{ID: f.Agent + ":" + f.ID, Agent: f.Agent, Project: f.Project, First: f.First, Last: f.Last, Files: n})
	}
	sort.SliceStable(ans.Sessions, func(i, j int) bool { return ans.Sessions[i].Last.After(ans.Sessions[j].Last) })
	return nil
}
