package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/cjt-hue/protranscend/internal/agent"
	"github.com/cjt-hue/protranscend/internal/engine"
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

// guard 在后台留意 AI 工具：它一启动就建一个系统还原点。
func guard(ctx context.Context, s *store.Store, sys engine.System, logf io.Writer) {
	const step = 20 * time.Second // 多查一次就多耗一点电，晚几十秒建还原点没有影响
	home, _ := os.UserHomeDir()
	last := map[string]string{}
	log := func(format string, v ...any) {
		fmt.Fprintf(logf, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, v...))
	}
	var checked, tried time.Time
	var recent, wasActive bool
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
		// 查会话记录要遍历很多文件，最多一分钟查一次。
		if len(cur) == 0 && now.Sub(checked) >= time.Minute {
			recent, checked = agent.Active(home, now.Add(-2*time.Minute)), now
		}
		active := len(cur) > 0 || recent
		if active && !wasActive && started == "" {
			started = "AI 工具"
		}
		wasActive = active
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
		select {
		case <-ctx.Done():
			return
		case <-time.After(step):
		}
	}
}

// addPoints 给 AI 改动清单补上每次会话开始前最近的还原点。
func addPoints(s *store.Store, ans *query.AIAnswer) error {
	ps, err := points(s)
	if err != nil {
		return err
	}
	for _, x := range ans.Sessions {
		for _, p := range ps {
			if p.At.Before(x.First) {
				x.Point = p.At
			}
		}
	}
	return nil
}
