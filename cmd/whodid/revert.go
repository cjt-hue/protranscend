package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/platform"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/revert"
	"github.com/cjt-hue/protranscend/internal/store"
)

// prompter 向用户提问。测试时会替换；正式运行时必须是用户本人在终端里操作。
type prompter struct {
	allowed func() error
	ask     func(question string) string
	quiet   bool          // 卸载 MSI 时不显示界面，只用于测试
	wait    time.Duration // 最多等卸载程序多久
}

func console() prompter {
	in := bufio.NewReader(os.Stdin)
	return prompter{allowed: platform.Interactive, wait: 10 * time.Minute, ask: func(q string) string {
		fmt.Print(q)
		s, _ := in.ReadString('\n')
		return strings.TrimSpace(s)
	}}
}

var reGroup = regexp.MustCompile(`^g\d+$`)

// reverter 执行一次撤销。
type reverter struct {
	*app
	prompter
	s   *store.Store
	e   *engine.Engine
	d   *query.DB
	dir string // 被移走或覆盖的文件存放在这里
}

func (a *app) revert(p prompter) error {
	if len(a.args) == 0 {
		return errors.New("需要写明撤销什么：编号（例如 whodid revert 42 43），或软件、AI 工具的名称（例如 whodid revert Anaconda）")
	}
	if err := p.allowed(); err != nil {
		return err
	}
	return a.withStore(func(s *store.Store, sys engine.System) error {
		if _, err := a.snap(s, sys, "撤销前"); err != nil { // 先记下现在的状态，撤销本身也能再撤销
			return err
		}
		d, err := a.load(s)
		if err != nil {
			return err
		}
		r := &reverter{a, p, s, engine.New(s, sys), d, filepath.Join(filepath.Dir(s.Path()), "removed")}
		chosen, err := r.choose()
		if err != nil || len(chosen) == 0 {
			return err
		}
		return r.run(chosen)
	})
}

// plan 检查能不能撤销，并返回实际要执行的变化。
func (r *reverter) plan(e query.Entry) (*model.Change, error) {
	c := e.Change
	if revert.Owned(c, e.Result) {
		return nil, fmt.Errorf("它是%s时带来的，请撤销那次安装", strings.TrimSpace(e.Result.Source))
	}
	if d := r.d.Reverted(c.ID); d != nil {
		return nil, errors.New("已经撤销过")
	}
	return revert.Rebase(c, r.d.State.Find(c.Category, c.Key), r.d.Changes, r.d.Results)
}

// choose 找出要撤销的变化，展示每一项会怎样，并由用户挑选。
func (r *reverter) choose() ([]query.Entry, error) {
	var list, maybe []query.Entry
	byID := true
	for _, x := range r.args {
		id, err := strconv.ParseInt(strings.TrimPrefix(x, "#"), 10, 64)
		if err != nil {
			byID = false
			break
		}
		e, err := r.d.Find(id)
		if err != nil {
			return nil, err
		}
		list = append(list, e)
	}
	group := len(r.args) == 1 && reGroup.MatchString(r.args[0])
	if group {
		byID = false
		list = nil
		for _, s := range r.d.AI(time.Time{}, "").Sessions {
			if s.Group == r.args[0] {
				list = s.Entries
			}
		}
		if list == nil {
			return nil, fmt.Errorf("没有找到分组 %s，可以用 whodid ai 查看", r.args[0])
		}
	}
	if !byID && !group {
		name := strings.Join(r.args, " ")
		if list, maybe = r.d.Match(name); len(list)+len(maybe) == 0 {
			return nil, fmt.Errorf("没有找到与“%s”有关的变化，可以用 whodid log 查看名称", name)
		}
	}
	// 从最近的开始撤销：同一个值改过几次时，只有这样才能一步步退回去。
	sort.SliceStable(list, func(i, j int) bool { return list[i].Change.ID > list[j].Change.ID })

	can := map[int64]query.Entry{}
	var order []int64
	for _, e := range list {
		id := e.Change.ID
		p, err := r.plan(e)
		if err != nil {
			fmt.Fprintf(r.out, "  #%d %s\n      不能撤销：%v\n", id, e.Text, err)
			continue
		}
		can[id] = e
		order = append(order, id)
		fmt.Fprintf(r.out, "  #%d %s\n      将会：%s\n", id, e.Text, r.effect(p, p != e.Change))
	}
	if len(maybe) > 0 {
		fmt.Fprintln(r.out, "\n下面这些只是同一时期发生，不确定是不是它造成的。确认无误后可以单独写编号撤销：")
		for _, e := range maybe {
			fmt.Fprintf(r.out, "  #%d %s\n", e.Change.ID, e.Text)
		}
	}
	if len(order) == 0 {
		return nil, errors.New("没有可以撤销的变化")
	}
	if byID {
		if r.ask("\n确认撤销？输入 yes 继续：") != "yes" {
			fmt.Fprintln(r.out, "已取消，没有改动任何东西")
			return nil, nil
		}
		return pick(can, order), nil
	}
	ans := r.ask("\n输入要撤销的编号，用空格隔开；输入 all 撤销上面全部可以撤销的；直接按回车取消：")
	if ans == "all" {
		return pick(can, order), nil
	}
	want := map[int64]bool{}
	for _, x := range strings.Fields(ans) {
		id, err := strconv.ParseInt(strings.TrimPrefix(x, "#"), 10, 64)
		if _, ok := can[id]; err != nil || !ok {
			return nil, fmt.Errorf("%q 不在上面可以撤销的编号里，没有改动任何东西", x)
		}
		want[id] = true
	}
	if len(want) == 0 {
		fmt.Fprintln(r.out, "已取消，没有改动任何东西")
		return nil, nil
	}
	var ids []int64
	for _, id := range order {
		if want[id] {
			ids = append(ids, id)
		}
	}
	return pick(can, ids), nil
}

func pick(m map[int64]query.Entry, ids []int64) []query.Entry {
	var out []query.Entry
	for _, id := range ids {
		out = append(out, m[id])
	}
	return out
}

// effect 用一句话说明撤销会做什么。
func (r *reverter) effect(c *model.Change, merged bool) string {
	s := ""
	switch {
	case c.Category == model.Software:
		u, err := platform.FindUninstaller(c.Key)
		if err != nil {
			return err.Error()
		}
		s = "打开它自己的卸载程序（" + u.Text + "），完成后检查残留"
	case revert.Command(c) != nil:
		s = "运行 " + strings.Join(revert.Command(c), " ")
	default:
		s = query.Describe(revert.Inverse(c))
		if merged {
			s += "；之后别的改动会保留"
		}
	}
	if revert.NeedsAdmin(c) {
		s += "（需要管理员终端）"
	}
	return s
}

func (r *reverter) run(list []query.Entry) error {
	failed := 0
	for _, e := range list {
		if err := r.one(e); err != nil {
			failed++
			fmt.Fprintf(r.out, "失败  #%d：%v\n", e.Change.ID, err)
			continue
		}
		fmt.Fprintf(r.out, "完成  #%d %s\n", e.Change.ID, e.Text)
	}
	for _, e := range list {
		if e.Change.Category == model.Env {
			fmt.Fprintln(r.out, "已经打开的终端和程序要重新打开，才会用上改回的环境变量")
			break
		}
	}
	for _, e := range list {
		if e.Change.Category == model.Software {
			r.residue(e)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d 项没有撤销成功", failed)
	}
	return nil
}

func (r *reverter) one(e query.Entry) error {
	// 前面几项可能改变了这一项的状态，也可能刚好有别的程序在改，所以动手前再查一次。
	c, err := r.plan(e)
	if err != nil {
		return err
	}
	if revert.NeedsAdmin(c) && !r.e.Sys.Elevated() {
		return errors.New("需要在管理员终端里运行")
	}
	if err := r.e.SetReverting(c); err != nil {
		return err
	}
	switch {
	case c.Category == model.Software:
		return r.uninstall(c)
	case revert.Command(c) != nil:
		if err := platform.Remove(c, r.dir); err != nil {
			return err
		}
	default:
		if err := platform.Restore(c, r.reveal, r.dir); err != nil {
			return platform.ExplainBusy(err, c.Current().Get("path"))
		}
	}
	if err := r.refresh(); err != nil {
		return err
	}
	if !revert.Same(c.Category, r.d.State.Find(c.Category, c.Key), c.Old) {
		return errors.New("写回之后再读取，和原来的值不一致；请用 whodid log 查看现在的状态")
	}
	return nil
}

func (r *reverter) refresh() error {
	if _, err := r.snap(r.s, r.e.Sys, "撤销"); err != nil {
		return err
	}
	d, err := r.load(r.s)
	if err == nil {
		r.d = d
	}
	return err
}

// reveal 取出加密保存的旧值。
func (r *reverter) reveal(hash string) (string, error) {
	b, err := r.s.Vault(hash)
	if err != nil {
		return "", err
	}
	if b == nil {
		return "", errors.New("没有保存旧值，不能恢复")
	}
	v, err := platform.Unseal(b)
	if err != nil {
		return "", fmt.Errorf("解密旧值: %w", err)
	}
	return string(v), nil
}

// uninstall 打开卸载程序，等到软件从系统的列表里消失。
func (r *reverter) uninstall(c *model.Change) error {
	u, err := platform.FindUninstaller(c.Key)
	if err != nil {
		return err
	}
	fmt.Fprintf(r.out, "正在卸载 %s，请在它的窗口里完成操作……\n", c.New.Get("name"))
	if err := u.Start(r.quiet); err != nil {
		return fmt.Errorf("打开卸载程序: %w", err)
	}
	for end := time.Now().Add(r.wait); time.Now().Before(end); time.Sleep(2 * time.Second) {
		if _, err := platform.FindUninstaller(c.Key); err != nil {
			break
		}
	}
	time.Sleep(2 * time.Second) // 卸载程序常常在注销登记之后还要清理一会儿
	if err := r.e.SetReverting(c); err != nil {
		return err
	}
	if err := r.refresh(); err != nil {
		return err
	}
	if r.d.State.Find(c.Category, c.Key) != nil {
		return errors.New("它还在已安装的软件列表里，可能在卸载窗口里取消了")
	}
	return nil
}

// residue 列出软件卸载后留下的东西。
func (r *reverter) residue(e query.Entry) {
	c := e.Change
	if r.d.State.Find(c.Category, c.Key) != nil || e.Result == nil {
		return
	}
	var left []string
	for _, o := range r.d.Changes {
		x := r.d.Results[o.ID]
		if o.Category == model.Software || o.Derived() || x == nil || x.Group != e.Result.Group || r.d.Reverted(o.ID) != nil {
			continue
		}
		if now := r.d.State.Find(o.Category, o.Key); now != nil && o.New != nil && revert.Same(o.Category, now, o.New) {
			left = append(left, fmt.Sprintf("  #%d %s", o.ID, query.Describe(o)))
		}
	}
	for _, d := range query.InstallDirs(c.New) {
		if fs, err := os.ReadDir(d); err == nil && len(fs) > 0 {
			left = append(left, fmt.Sprintf("  文件夹 %s 还有 %d 项，里面可能是你的数据，请自己确认后再删", d, len(fs)))
		}
	}
	if len(left) == 0 {
		fmt.Fprintf(r.out, "%s 已卸载，没有发现残留\n", c.New.Get("name"))
		return
	}
	fmt.Fprintf(r.out, "%s 已卸载，还留下这些；带编号的可以继续用 whodid revert 撤销：\n%s\n", c.New.Get("name"), strings.Join(left, "\n"))
}
