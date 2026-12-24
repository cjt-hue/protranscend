// whodid：命令、文件类型、进程或端口突然不对劲时，查出是哪次改动造成的、谁改的。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/platform"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/store"
)

const usage = `whodid：电脑突然不对劲时，查出是哪次改动造成的、谁改的

倒查
  whodid cmd python          这个命令现在指向哪里，什么时候变的，谁改的
  whodid ext .mp4            默认打开方式什么时候变的
  whodid proc xx.exe         这个程序属于哪个软件，靠什么自动启动（也可以写进程号）
  whodid port 8080           谁占用了这个端口

体检
  whodid checkup             现在环境里的问题，以及软件和系统以前报过的错误（包括安装本工具之前的）

AI 改了什么
  whodid ai --since 7d       每次 AI 会话改了什么、改之前是什么、执行了哪条命令
  whodid show 42             查看一条变化的全部细节

撤销（会先说明后果，由你确认）
  whodid revert 42 43        按编号撤销
  whodid revert Anaconda     列出某个软件或 AI 工具造成的变化，挑选后撤销
  whodid point               建一个系统还原点；增强模式下 AI 工具启动时会自动建（whodid point off 可关闭）

标记
  whodid mark start 任务名    记下开始；结束时用 mark end，之后 whodid diff 任务名 只看这段时间

保护文件
  whodid protect D:\项目     备份一个文件夹，之后持续保存历史版本；不写文件夹时列出已保护的
  whodid files --since 7d    每次 AI 会话改了哪些文件
  whodid restore a1b2c3d4    恢复一次会话改过的全部文件；写 F12 时只恢复一个
  whodid unprotect D:\项目   停止保护并删除历史版本

时间线
  whodid log --since 3d      最近三天的变化，按来源分组
  whodid mark "一切正常"      记下一个正常的时刻
  whodid diff "一切正常"      和那个时刻相比，现在有什么不同（也可以写时间）

给 AI 用
  whodid mcp                 启动 MCP 服务，由 AI 软件调用，不需要手动运行

记录
  whodid snap                立即记录一次
  whodid install             安装并在登录后自动记录（加 --enhanced 可查到具体进程，需要管理员）
  whodid uninstall           停止记录并移除程序，保留数据
  whodid status              查看记录情况
  whodid purge               清空全部记录

倒查和时间线命令都可以加 --json 输出原始数据，加 --all 显示全部内容。
时间可以写成 3d、12h、yesterday、2026-12-24 或 "2026-12-24 20:30"。
`

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "出错了：", err)
		os.Exit(1)
	}
}

type app struct {
	out     io.Writer
	warn    io.Writer // 提示和警告，与结果分开
	jsonOut bool
	all     bool
	args    []string
}

func run(args []string, out, warn io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(out, usage)
		return nil
	}
	name := args[0]
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	a := &app{out: out, warn: warn}
	fs.BoolVar(&a.jsonOut, "json", false, "")
	fs.BoolVar(&a.all, "all", false, "")
	since := fs.String("since", "3d", "")
	category := fs.String("category", "", "")
	enhanced := fs.Bool("enhanced", false, "")
	yes := fs.Bool("yes", false, "")
	quiet := fs.Bool("quiet", false, "")
	// 标准库遇到第一个普通参数就停止解析选项；这里允许选项写在任意位置。
	for rest := args[1:]; len(rest) > 0; {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Fprint(out, usage)
				return err
			}
			return fmt.Errorf("选项有误：%w", err)
		}
		if rest = fs.Args(); len(rest) > 0 {
			a.args = append(a.args, rest[0])
			rest = rest[1:]
		}
	}

	switch name {
	case "cmd":
		return a.withDB("命令名，例如 whodid cmd python", func(d *query.DB, _ engine.System) error {
			// 只查系统记录；带路径或扩展名以外的写法没有意义。
			ans := d.Cmd(a.args[0], platform.CurrentPath())
			return a.print(ans, func() string { return ans.Text(d, a.all) })
		})
	case "ext":
		return a.withDB("扩展名，例如 whodid ext .mp4", func(d *query.DB, _ engine.System) error {
			ans, err := d.Ext(a.args[0])
			if err != nil {
				return err
			}
			return a.print(ans, func() string { return ans.Text(d, a.all) })
		})
	case "proc":
		return a.withDB("进程名或进程号，例如 whodid proc xx.exe", func(d *query.DB, sys engine.System) error {
			ps, err := platform.Processes()
			if err != nil {
				return err
			}
			list, err := d.Proc(a.args[0], ps, sys.WinDir)
			if err != nil {
				return err
			}
			return a.print(list, func() string { return query.ProcText(d, list) })
		})
	case "port":
		return a.withDB("端口号，例如 whodid port 8080", func(d *query.DB, sys engine.System) error {
			n, err := strconv.ParseUint(a.args[0], 10, 16)
			if err != nil || n == 0 {
				return fmt.Errorf("%q 不是有效的端口号", a.args[0])
			}
			socks, err := platform.Listeners()
			if err != nil {
				return err
			}
			ps, err := platform.Processes()
			if err != nil {
				return err
			}
			uses := d.Port(uint16(n), socks, ps, sys.WinDir)
			return a.print(uses, func() string { return query.PortText(d, uint16(n), uses) })
		})
	case "log":
		return a.withStore(func(s *store.Store, _ engine.System) error {
			d, err := a.load(s)
			if err != nil {
				return err
			}
			marks, err := s.Marks()
			if err != nil {
				return err
			}
			o := query.LogOptions{All: a.all, Category: model.Category(*category)}
			if o.Category != "" && o.Category.Label() == "" {
				var names []string
				for _, c := range model.AllCategories {
					names = append(names, string(c))
				}
				return fmt.Errorf("没有这个类别，可选：%s", strings.Join(names, "、"))
			}
			if o.Since, err = query.ParseTime(*since, d.Now, marks); err != nil {
				return err
			}
			g := d.Log(o)
			return a.print(g, func() string { return query.LogText(d, g, o) })
		})
	case "ai":
		return a.withStore(func(s *store.Store, sys engine.System) error {
			if _, err := a.snap(s, sys, "倒查"); err != nil {
				return err
			}
			d, err := a.load(s)
			if err != nil {
				return err
			}
			marks, err := s.Marks()
			if err != nil {
				return err
			}
			if !sinceSet(fs) {
				*since = "7d"
			}
			t, err := query.ParseTime(*since, d.Now, marks)
			if err != nil {
				return err
			}
			ans := d.AI(t, strings.Join(a.args, " "))
			if err := addExtras(s, sys, &ans, t); err != nil {
				fmt.Fprintln(a.warn, "注意：", err)
			}
			return a.print(ans, func() string { return query.AIText(d, ans, t, a.all) })
		})
	case "show":
		return a.withDB("变化的编号，例如 whodid show 42", func(d *query.DB, _ engine.System) error {
			id, err := strconv.ParseInt(strings.TrimPrefix(a.args[0], "#"), 10, 64)
			if err != nil {
				return fmt.Errorf("%q 不是编号", a.args[0])
			}
			e, err := d.Find(id)
			if err != nil {
				return err
			}
			return a.print(e, func() string { return query.ShowText(d, e) })
		})
	case "revert":
		return a.revert(console())
	case "protect", "unprotect":
		return a.protect(name == "unprotect", console())
	case "checkup":
		if len(a.args) > 0 {
			return errors.New("checkup 不需要其他参数，可以加 --since 30d 或 --all")
		}
		if !sinceSet(fs) {
			*since = "90d"
		}
		return a.checkup(*since)
	case "files":
		if !sinceSet(fs) {
			*since = "7d"
		}
		t, err := query.ParseTime(*since, time.Now(), nil)
		if err != nil {
			return err
		}
		return a.files(t)
	case "restore":
		return a.restore(console())
	case "point":
		return a.point()
	case "diff":
		return a.withStore(func(s *store.Store, _ engine.System) error { return a.diff(s) })
	case "mark":
		err := a.withStore(func(s *store.Store, sys engine.System) error {
			name := markName(a.args)
			if name == "" {
				return a.listMarks(s)
			}
			if _, err := a.snap(s, sys, "标记"); err != nil {
				return err
			}
			if err := s.AddMark(name, time.Now()); err != nil {
				return err
			}
			if !*quiet {
				fmt.Fprintf(out, "已记下“%s”。以后运行 whodid diff \"%s\" 就能看到区别\n", name, strings.TrimSuffix(strings.TrimSuffix(name, markStart), markEnd))
			}
			return nil
		})
		// 给 AI 工具的钩子用时加 --quiet：记录失败也不能让钩子报错，以免卡住 AI。
		if err != nil && *quiet {
			fmt.Fprintln(warn, "提示：没能记下标记：", err)
			return nil
		}
		return err
	case "snap":
		return a.withStore(func(s *store.Store, sys engine.System) error {
			o, err := a.snap(s, sys, "手动")
			if err != nil || *quiet {
				return err
			}
			if a.jsonOut {
				return a.print(o, nil)
			}
			if o.Baseline {
				fmt.Fprintln(out, "第一次记录完成，之后的变化都会和这次对比")
				return nil
			}
			n := 0
			for _, c := range o.Changes {
				if !c.Derived() {
					n++
				}
			}
			if n == 0 {
				fmt.Fprintln(out, "记录完成，没有新变化")
			} else {
				fmt.Fprintf(out, "记录完成，发现 %d 处新变化，运行 whodid log 查看\n", n)
			}
			return nil
		})
	case "watch":
		return a.watch()
	case "mcp":
		return serveMCP(context.Background(), &mcp.StdioTransport{})
	case "install":
		return a.install(*enhanced)
	case "uninstall":
		if err := platform.Uninstall(a.say); err != nil {
			return err
		}
		return a.withStore(func(s *store.Store, _ engine.System) error {
			if v, _ := s.Meta("sysmon:ours"); v != "" {
				a.say("Sysmon 仍在运行，不需要的话可以在管理员终端里执行 whodid sysmon off")
			}
			a.say("记录数据保留在 " + s.Path())
			return nil
		})
	case "sysmon":
		return a.sysmon()
	case "status":
		return a.withStore(a.status)
	case "purge":
		return a.purge(*yes)
	case "help", "-h", "--help":
		fmt.Fprint(out, usage)
		return nil
	}
	return fmt.Errorf("没有 %s 这个命令，运行 whodid help 查看用法", name)
}

func sinceSet(fs *flag.FlagSet) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == "since" })
	return set
}

func (a *app) say(s string) { fmt.Fprintln(a.out, s) }

func (a *app) print(v any, text func() string) error {
	if !a.jsonOut {
		_, err := io.WriteString(a.out, text())
		return err
	}
	e := json.NewEncoder(a.out)
	e.SetIndent("", "  ")
	e.SetEscapeHTML(false)
	return e.Encode(v)
}

func dbPath() (string, error) {
	dir, err := platform.DataDir()
	return filepath.Join(dir, "whodid.db"), err
}

func (a *app) withStore(f func(*store.Store, engine.System) error) error {
	sys, err := platform.System()
	if err != nil {
		return err
	}
	path, err := dbPath()
	if err != nil {
		return err
	}
	s, err := store.Open(path)
	if err != nil {
		return err
	}
	defer s.Close()
	if s.Recovered != "" {
		fmt.Fprintln(a.warn, "注意：", s.Recovered)
	}
	return f(s, sys)
}

// withDB 用于倒查命令：先补记一次最新状态，保证刚发生的变化也能查到。
func (a *app) withDB(need string, f func(*query.DB, engine.System) error) error {
	if len(a.args) != 1 {
		return fmt.Errorf("需要一个%s", need)
	}
	return a.withStore(func(s *store.Store, sys engine.System) error {
		if o, err := a.snap(s, sys, "倒查"); err != nil {
			return err
		} else if o.Baseline {
			fmt.Fprintln(a.warn, "提示：这是第一次记录，只能看到现在的状态；以后的变化才能倒查")
		}
		d, err := a.load(s)
		if err != nil {
			return err
		}
		return f(d, sys)
	})
}

func (a *app) load(s *store.Store) (*query.DB, error) { return query.Load(s, time.Now()) }

func (a *app) snap(s *store.Store, sys engine.System, reason string) (*engine.Outcome, error) {
	o, err := engine.New(s, sys).Snap(reason)
	if err != nil {
		return nil, err
	}
	for _, w := range o.Warnings {
		fmt.Fprintln(a.warn, "注意：", w)
	}
	return o, nil
}

func (a *app) diff(s *store.Store) error {
	d, err := a.load(s)
	if err != nil {
		return err
	}
	marks, err := s.Marks()
	if err != nil {
		return err
	}
	label := strings.Join(a.args, " ")
	if label == "" {
		if len(marks) == 0 {
			return errors.New("还没有标记，可以写一个时间，例如 whodid diff 3d")
		}
		label = marks[0].Name
	}
	// 有“名称 开始 / 结束”这一对标记时，只看这两个时刻之间。
	var end time.Time
	for _, m := range marks {
		if m.Name == label+markStart {
			label = m.Name
			for _, e := range marks {
				if e.Name == strings.TrimSuffix(label, markStart)+markEnd && e.At.After(m.At) {
					end = e.At
					break
				}
			}
			break
		}
	}
	t, err := query.ParseTime(label, d.Now, marks)
	if err != nil {
		return err
	}
	from, err := s.StateAt(t)
	if errors.Is(err, store.ErrNoData) {
		return fmt.Errorf("那时还没有开始记录，最早只能对比到 %s", query.Clock(d.First, d.Now))
	}
	if err != nil {
		return err
	}
	if !end.IsZero() {
		if d.State, err = s.StateAt(end); err != nil {
			return err
		}
		label = strings.TrimSuffix(label, markStart) + " 期间"
	}
	list := d.Compare(from, a.all)
	return a.print(list, func() string { return query.CompareText(d, "“"+label+"”（"+query.Clock(t, d.Now)+"）", list) })
}

func (a *app) listMarks(s *store.Store) error {
	marks, err := s.Marks()
	if err != nil {
		return err
	}
	return a.print(marks, func() string {
		if len(marks) == 0 {
			return "还没有标记。运行 whodid mark \"一切正常\" 记下现在\n"
		}
		var b strings.Builder
		for _, m := range marks {
			fmt.Fprintf(&b, "%s  %s\n", query.Clock(m.At, time.Now()), m.Name)
		}
		return b.String()
	})
}

func (a *app) watch() error {
	return a.withStore(func(s *store.Store, sys engine.System) error {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		ctx, err := platform.WatchLock(ctx)
		if err != nil {
			return err
		}
		logf, err := openLog(filepath.Join(filepath.Dir(s.Path()), "watch.log"))
		if err != nil {
			return err
		}
		defer logf.Close()
		notify, err := platform.Notify(ctx)
		if err != nil {
			return err
		}
		a.say("正在后台记录，按 Ctrl+C 停止")
		go guard(ctx, s, sys, logf)
		lastWarn := ""
		engine.New(s, sys).Watch(ctx, engine.DefaultWatch, notify, func(o *engine.Outcome, err error) {
			now := time.Now().Format("2006-01-02 15:04:05")
			if err != nil {
				fmt.Fprintf(logf, "%s 记录失败：%v\n", now, err)
				return
			}
			if n := len(o.Changes); n > 0 {
				fmt.Fprintf(logf, "%s 记录了 %d 条变化\n", now, n)
			}
			// 同样的警告只写一次，避免日志越来越大。
			if w := strings.Join(o.Warnings, "；"); w != lastWarn {
				lastWarn = w
				if w != "" {
					fmt.Fprintf(logf, "%s 注意：%s\n", now, w)
				}
			}
		})
		return nil
	})
}

func openLog(path string) (*os.File, error) {
	if fi, err := os.Stat(path); err == nil && fi.Size() > 1<<20 {
		os.Rename(path, path+".old") // 失败时继续写原文件即可
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
}

func (a *app) install(enhanced bool) error {
	return a.withStore(func(s *store.Store, sys engine.System) error {
		if enhanced {
			ours, err := platform.SysmonOn(a.say)
			if err != nil {
				return err
			}
			if ours {
				if err := s.SetMeta("sysmon:ours", "1"); err != nil {
					return err
				}
			}
			// 之后改由管理员身份记录，需要重新建立基线的类别在这里重置。
			if err := s.ResetPrivileged(); err != nil {
				return err
			}
		}
		if err := platform.Install(enhanced, a.say); err != nil {
			return err
		}
		a.say("后台记录已经开始。想马上试试，可以运行 whodid status")
		return nil
	})
}

func (a *app) sysmon() error {
	return a.withStore(func(s *store.Store, _ engine.System) error {
		if len(a.args) != 1 || a.args[0] != "on" && a.args[0] != "off" {
			a.say("Sysmon：" + platform.SysmonState())
			return nil
		}
		if a.args[0] == "on" {
			ours, err := platform.SysmonOn(a.say)
			if err != nil || !ours {
				return err
			}
			return s.SetMeta("sysmon:ours", "1")
		}
		if v, err := s.Meta("sysmon:ours"); err != nil {
			return err
		} else if v == "" {
			return errors.New("现有的 Sysmon 不是由 whodid 启用的，请用当初安装它的方式停用")
		}
		if err := platform.SysmonOff(a.say); err != nil {
			return err
		}
		return s.SetMeta("sysmon:ours", "")
	})
}

func (a *app) status(s *store.Store, sys engine.System) error {
	st, err := s.Stats()
	if err != nil {
		return err
	}
	now := time.Now()
	running := "没有运行（只有手动执行命令时才会记录）"
	if platform.WatchRunning() {
		running = "正在运行"
	}
	a.say("后台记录：" + running)
	if folders, err := s.Folders(); err != nil {
		return err
	} else if len(folders) > 0 {
		a.say("受保护的文件夹：" + strings.Join(folders, "、"))
	}
	if ps, err := points(s); err != nil {
		return err
	} else if len(ps) > 0 {
		a.say("最近的还原点：" + query.Clock(ps[len(ps)-1].At, now))
	}
	if msg, err := s.Meta("points:error"); err != nil {
		return err
	} else if msg != "" {
		a.say("还原点：" + msg)
	}
	a.say("Sysmon：" + platform.SysmonState())
	if st.First.IsZero() {
		a.say("还没有任何记录")
	} else {
		a.say("开始记录：" + query.Clock(st.First, now))
		a.say(fmt.Sprintf("变化总数：%d", st.Changes))
		for _, c := range model.AllCategories {
			t, err := s.LastSeen(c)
			if err != nil {
				return err
			}
			if t.IsZero() {
				a.say("  " + c.Label() + "：还没有成功读取过")
			} else if now.Sub(t) > time.Hour {
				a.say("  " + c.Label() + "：上次读取是 " + query.Clock(t, now))
			}
		}
	}
	if gap, err := s.Meta("gap"); err != nil {
		return err
	} else if gap != "" {
		a.say(gap)
	}
	a.say(fmt.Sprintf("数据：%s（%.1f MB）", s.Path(), float64(st.Size)/(1<<20)))
	return nil
}

func (a *app) purge(yes bool) error {
	path, err := dbPath()
	if err != nil {
		return err
	}
	if !yes {
		fmt.Fprintf(a.out, "将永久删除全部记录、受保护文件夹的历史版本和撤销时留下的备份（%s），不能恢复。输入 yes 继续：", path)
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.TrimSpace(line) != "yes" {
			a.say("已取消")
			return nil
		}
	}
	if platform.WatchRunning() {
		if err := platform.StopWatch(); err != nil {
			return err
		}
		a.say("后台记录已停止，下次登录或运行 whodid install 时会重新开始")
	}
	extra, err := filepath.Glob(path + ".*") // 备份和损坏时留下的旧文件
	if err != nil {
		return err
	}
	for _, f := range append(extra, path, path+"-wal", path+"-shm", filepath.Join(filepath.Dir(path), "watch.log"), filepath.Join(filepath.Dir(path), "watch.log.old")) {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, d := range []string{"removed", "files"} {
		if err := os.RemoveAll(filepath.Join(filepath.Dir(path), d)); err != nil {
			return err
		}
	}
	a.say("已清空")
	return nil
}
