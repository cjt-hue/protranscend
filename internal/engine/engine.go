// Package engine 把采集、对比、日志和来源判断串起来。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/cjt-hue/protranscend/internal/agent"
	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/resolve"
	"github.com/cjt-hue/protranscend/internal/store"
	"github.com/cjt-hue/protranscend/internal/sysmon"
)

const (
	reanalyze  = 30 * time.Minute    // 新证据出现后，回头重新判断这段时间内的变化
	lookback   = 60 * time.Minute    // 判断时参考这段时间内的安装
	keepEvents = 30 * 24 * time.Hour // 日志事件保留时间
	keepVault  = 90 * 24 * time.Hour // 加密的旧值不再使用后保留多久
	maxEvents  = 200_000             // 单次最多读取的日志条数
)

// Source 采集一类状态。
type Source struct {
	Category   model.Category
	Privileged bool // 管理员与普通用户看到的内容不同
	Collect    func(Input) (model.Items, error)
}

// Input 是采集一类状态时可用的信息。
type Input struct {
	Secret    []byte
	Prev, Now model.State              // 上一次的状态；本次已采集到的部分
	Seal      func(hash, value string) // 加密保存不能明文存的原值
}

// 读取 Sysmon 日志时的两种正常失败。
var (
	ErrNoSysmon       = errors.New("没有启用 Sysmon")
	ErrSysmonNoAccess = errors.New("没有权限读取 Sysmon 日志")
)

// System 是引擎依赖的操作系统能力，测试时可以替换。
type System struct {
	Sources    []Source
	Elevated   func() bool
	Signer     func(path string) string
	WinDir     string
	ReadSysmon func(after uint64, each func(xml string) bool) error
	Encrypt    func([]byte) ([]byte, error)          // 只有当前 Windows 用户能解密；为 nil 时不保存原值
	Commands   func(since time.Time) []agent.Command // AI 工具执行过的命令；为 nil 时不读取
}

// Engine 负责记录。
type Engine struct {
	Store *store.Store
	Sys   System
	Now   func() time.Time
}

func New(s *store.Store, sys System) *Engine { return &Engine{Store: s, Sys: sys, Now: time.Now} }

// Outcome 是一次记录的结果。
type Outcome struct {
	Changes  []*model.Change
	Warnings []string
	Baseline bool // 第一次记录
	Took     map[model.Category]time.Duration
	Events   int
}

// Snap 采集一次，保存变化并判断来源。
func (e *Engine) Snap(reason string) (*Outcome, error) {
	for try := 0; ; try++ {
		o, err := e.snap(reason)
		if errors.Is(err, store.ErrStale) && try < 3 {
			continue // 后台记录刚好同时完成，用更新的状态重来
		}
		return o, err
	}
}

func (e *Engine) snap(reason string) (*Outcome, error) {
	secret, err := e.Store.Secret()
	if err != nil {
		return nil, err
	}
	o := &Outcome{Took: map[model.Category]time.Duration{}}
	started := e.Now()
	prev, err := e.Store.StateAt(started)
	if errors.Is(err, store.ErrNoData) {
		o.Baseline, prev = true, model.State{}
	} else if err != nil {
		return nil, err
	}

	seal, saveVault, err := e.vault(started)
	if err != nil {
		return nil, err
	}
	now := model.State{}
	priv := strconv.FormatBool(e.Sys.Elevated())
	for _, s := range e.Sys.Sources {
		if s.Privileged {
			k := "elevated:" + string(s.Category)
			was, err := e.Store.Meta(k)
			if err != nil {
				return nil, err
			}
			if was == "" {
				if err := e.Store.SetMeta(k, priv); err != nil {
					return nil, err
				}
			} else if was != priv {
				o.Warnings = append(o.Warnings, fmt.Sprintf("跳过%s：平时%s，这次权限不同，对比会不准", s.Category.Label(),
					map[string]string{"true": "以管理员身份记录", "false": "以普通用户身份记录"}[was]))
				continue
			}
		}
		t := time.Now()
		items, err := s.Collect(Input{Secret: secret, Prev: prev, Now: now, Seal: seal})
		o.Took[s.Category] = time.Since(t)
		if err != nil {
			o.Warnings = append(o.Warnings, fmt.Sprintf("没有读到%s：%v", s.Category.Label(), err))
			continue
		}
		now[s.Category] = items
	}
	if len(now) == 0 {
		return nil, fmt.Errorf("没有读到任何状态：%v", o.Warnings)
	}

	if err := saveVault(); err != nil {
		return nil, err
	}

	reverting, err := e.reverting(started)
	if err != nil {
		return nil, err
	}
	enrich := func(before, after model.State, changes []*model.Change) { e.enrich(before, after, changes, reverting) }
	o.Changes, err = e.Store.Commit(store.Collected{Started: started, Done: e.Now(), Reason: reason, State: now}, enrich)
	if err != nil {
		return nil, err
	}
	if o.Events, err = e.ingest(); err != nil && !errors.Is(err, ErrNoSysmon) && !errors.Is(err, ErrSysmonNoAccess) {
		o.Warnings = append(o.Warnings, fmt.Sprintf("读取 Sysmon 日志失败：%v", err))
	}
	if len(o.Changes) > 0 || o.Events > 0 {
		if err := e.Attribute(); err != nil {
			return nil, err
		}
	}
	return o, nil
}

// Reverting 记下正在撤销哪条变化。后台记录可能抢先发现写回的值，所以要存进数据库，而不是只放在内存里。
type Reverting struct {
	ID       int64          `json:"id"`
	Category model.Category `json:"category"`
	Key      string         `json:"key"`
	At       time.Time      `json:"at"`
}

// SetReverting 在写回旧值之前调用。
func (e *Engine) SetReverting(c *model.Change) error {
	b, err := json.Marshal(Reverting{c.ID, c.Category, c.Key, e.Now()})
	if err != nil {
		return err
	}
	return e.Store.SetMeta("reverting", string(b))
}

func (e *Engine) reverting(now time.Time) (Reverting, error) {
	var r Reverting
	v, err := e.Store.Meta("reverting")
	if err != nil || v == "" {
		return r, err
	}
	if err := json.Unmarshal([]byte(v), &r); err != nil {
		return r, err
	}
	if now.Sub(r.At) > time.Minute {
		return Reverting{}, nil
	}
	return r, nil
}

// vault 返回供采集时使用的加密函数，以及采集后统一保存的函数。
func (e *Engine) vault(now time.Time) (seal func(hash, value string), save func() error, err error) {
	if e.Sys.Encrypt == nil {
		return func(string, string) {}, func() error { return nil }, nil
	}
	known, err := e.Store.Vaulted()
	if err != nil {
		return nil, nil, err
	}
	fresh := map[string][]byte{}
	var using []string
	seal = func(hash, value string) {
		if known[hash] {
			using = append(using, hash)
		} else if b, err := e.Sys.Encrypt([]byte(value)); err == nil { // 加密失败时只是以后不能恢复
			fresh[hash] = b
		}
	}
	save = func() error {
		// 没有新值时每天更新一次时间就够了，避免每次记录都写数据库。
		day := now.Format("2006-01-02")
		last, err := e.Store.Meta("vault:day")
		if err != nil || len(fresh) == 0 && last == day {
			return err
		}
		if err := e.Store.SaveVault(fresh, using, now, now.Add(-keepVault)); err != nil {
			return err
		}
		return e.Store.SetMeta("vault:day", day)
	}
	return seal, save, nil
}

// enrich 给新变化补上附带标记和程序签名。
func (e *Engine) enrich(before, after model.State, changes []*model.Change, rv Reverting) {
	resolve.MarkDerived(before, after, changes)
	cache := map[string]string{}
	for _, c := range changes {
		if rv.ID != 0 && rv.Category == c.Category && rv.Key == c.Key {
			if c.Extra == nil {
				c.Extra = map[string]string{}
			}
			c.Extra["revert"] = strconv.FormatInt(rv.ID, 10)
		}
		if c.New == nil || c.Derived() {
			continue
		}
		switch c.Category {
		case model.Service, model.Driver, model.Autostart, model.Task, model.Assoc, model.PathExe, model.Security:
		default:
			continue
		}
		for _, p := range attribute.Targets(c) {
			s, ok := cache[p]
			if !ok {
				s = e.Sys.Signer(p)
				cache[p] = s
			}
			if s != "" {
				if c.Extra == nil {
					c.Extra = map[string]string{}
				}
				c.Extra["signer"] = s
				break
			}
		}
	}
}

// ingest 把新的 Sysmon 事件存进数据库，返回新事件数。
func (e *Engine) ingest() (int, error) {
	v, err := e.Store.Meta("sysmon:bookmark")
	if err != nil {
		return 0, err
	}
	after, _ := strconv.ParseUint(v, 10, 64)
	var procs []store.Process
	var writes []store.Write
	last, n := after, 0
	err = e.Sys.ReadSysmon(after, func(text string) bool {
		p, w, err := sysmon.Parse(text)
		if err != nil {
			return true // 单条损坏不影响其余
		}
		if p != nil {
			procs = append(procs, *p)
		}
		if w != nil {
			writes = append(writes, *w)
		}
		if id := sysmon.RecordID(text); id > 0 {
			last = id
		}
		n++
		return n < maxEvents
	})
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	if err := e.Store.SaveEvents(procs, writes, strconv.FormatUint(last, 10)); err != nil {
		return 0, err
	}
	return n, e.Store.PruneEvents(e.Now().Add(-keepEvents))
}

// Attribute 判断最近变化的来源。安装程序往往最后才登记自己，
// 所以每次都连同之前一段时间的变化一起重新判断。
func (e *Engine) Attribute() error {
	now := e.Now()
	all, err := e.Store.Changes(now.Add(-lookback))
	if err != nil {
		return err
	}
	var cs []*model.Change
	first := now
	for _, c := range all {
		if !c.Derived() {
			cs = append(cs, c)
			if c.After.Before(first) {
				first = c.After
			}
		}
	}
	if len(cs) == 0 {
		return nil
	}
	if limit := now.Add(-keepEvents); first.Before(limit) {
		first = limit
	}
	st, err := e.Store.StateAt(now.Add(time.Second))
	if err != nil {
		return err
	}
	writes, err := e.Store.Writes(first.Add(-time.Hour))
	if err != nil {
		return err
	}
	// 安装程序的上级进程可能早就启动了。
	procs, err := e.Store.Processes(first.Add(-24 * time.Hour))
	if err != nil {
		return err
	}
	var cmds []agent.Command
	if e.Sys.Commands != nil {
		cmds = e.Sys.Commands(first.Add(-time.Minute))
	}
	res := attribute.Analyze(attribute.Input{Commands: cmds, Changes: cs, Software: st[model.Software], Downloads: st[model.Download],
		Processes: procs, Writes: writes, WinDir: e.Sys.WinDir})
	var list []store.Attribution
	for _, c := range cs {
		if c.At.Before(now.Add(-reanalyze)) {
			continue
		}
		r := res[c.ID]
		a := store.Attribution{ChangeID: c.ID, Exact: r.Exact, Body: r}
		for _, ev := range r.Evidence {
			a.Evidence = append(a.Evidence, store.Evidence{Source: r.Source, Kind: ev.Kind, Score: ev.Score, Text: ev.Text})
		}
		list = append(list, a)
	}
	return e.Store.SaveAttributions(list)
}

// WatchOptions 控制后台监听的节奏。
type WatchOptions struct {
	Quiet    time.Duration // 最后一次通知后安静多久才采集
	MaxWait  time.Duration // 通知一直不停时，最多等多久
	Interval time.Duration // 没有通知时，多久完整核对一次
}

// DefaultWatch 是默认节奏。
var DefaultWatch = WatchOptions{Quiet: 3 * time.Second, MaxWait: 30 * time.Second, Interval: 10 * time.Minute}

// Watch 收到通知后采集，并定期核对，直到 ctx 结束。单次失败交给 report，不会中断监听。
func (e *Engine) Watch(ctx context.Context, opt WatchOptions, notify <-chan string, report func(*Outcome, error)) {
	snap := func(reason string) {
		o, err := e.Snap(reason)
		report(o, err)
	}
	snap("启动")
	tick := time.NewTicker(opt.Interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			snap("定期核对")
		case <-notify:
			quiet, limit := time.NewTimer(opt.Quiet), time.After(opt.MaxWait)
		settle:
			for {
				select {
				case <-ctx.Done():
					return
				case <-notify:
					quiet.Reset(opt.Quiet)
				case <-quiet.C:
					break settle
				case <-limit:
					break settle
				}
			}
			snap("系统通知")
		}
	}
}
