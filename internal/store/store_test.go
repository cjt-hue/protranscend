package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/model"
)

func open(t *testing.T) *Store {
	t.Helper()
	// 中文和特殊字符的用户名在 Windows 上很常见。
	s, err := Open(filepath.Join(t.TempDir(), "用户 #1%20", "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func items(kv ...string) model.Items {
	m := model.Items{}
	for i := 0; i < len(kv); i += 2 {
		m.Add(kv[i], map[string]string{"v": kv[i+1]})
	}
	return m
}

var t0 = time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)

func commit(t *testing.T, s *Store, minute int, st model.State) []*model.Change {
	t.Helper()
	at := t0.Add(time.Duration(minute) * time.Minute)
	cs, err := s.Commit(Collected{Started: at, Done: at.Add(time.Second), Reason: "test", State: st}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestCommitAndRestore(t *testing.T) {
	s := open(t)
	if _, err := s.StateAt(t0); !errors.Is(err, ErrNoData) {
		t.Fatal("空库应返回 ErrNoData:", err)
	}
	if cs := commit(t, s, 0, model.State{model.Env: items("a", "1", "b", "1")}); len(cs) != 0 {
		t.Error("第一次采集是基线，不应产生变化")
	}
	if cs := commit(t, s, 1, model.State{model.Env: items("a", "1", "b", "1")}); len(cs) != 0 {
		t.Error("没有变化时不应产生记录")
	}
	cs := commit(t, s, 2, model.State{model.Env: items("a", "2", "c", "1")})
	if len(cs) != 3 {
		t.Fatalf("应有改、增、删 3 条: %d", len(cs))
	}
	if !cs[0].After.Equal(t0.Add(time.Minute)) {
		t.Error("After 应是上一次确认没变的时间，而不是上一次有变化的时间:", cs[0].After)
	}
	// 新类别首次出现也是基线；没有采集到的类别保持不变。
	if cs := commit(t, s, 3, model.State{model.Service: items("s", "1")}); len(cs) != 0 {
		t.Errorf("采集失败的类别不能被当成全部删除: %+v", cs)
	}
	commit(t, s, 4, model.State{model.Service: items()})

	for min, want := range map[int]model.State{
		1: {model.Env: items("a", "1", "b", "1")},
		2: {model.Env: items("a", "2", "c", "1")},
		3: {model.Env: items("a", "2", "c", "1"), model.Service: items("s", "1")},
		4: {model.Env: items("a", "2", "c", "1"), model.Service: items()},
	} {
		got, err := s.StateAt(t0.Add(time.Duration(min)*time.Minute + 30*time.Second))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("第 %d 分钟的状态不对: %v %v", min, got, err)
		}
	}
}

func TestStaleRejected(t *testing.T) {
	s := open(t)
	commit(t, s, 5, model.State{model.Env: items("a", "new")})
	_, err := s.Commit(Collected{Started: t0, Done: t0.Add(time.Hour), State: model.State{model.Env: items("a", "old")}}, nil)
	if !errors.Is(err, ErrStale) {
		t.Error("更早开始的采集不能覆盖新结果:", err)
	}
}

func TestFullStateRotation(t *testing.T) {
	s := open(t)
	commit(t, s, 0, model.State{model.Env: items()})
	for i := 1; i <= 8; i++ {
		var kv []string
		for j := range 100 {
			kv = append(kv, fmt.Sprint("k", j), fmt.Sprint(i))
		}
		commit(t, s, i, model.State{model.Env: items(kv...)})
	}
	var full int
	s.db.QueryRow(`SELECT count(*) FROM snapshots WHERE state IS NOT NULL`).Scan(&full)
	if full != 3 {
		t.Errorf("800 条变化应触发 2 次完整保存，加基线共 3 份: %d", full)
	}
	for i := 1; i <= 8; i++ {
		st, err := s.StateAt(t0.Add(time.Duration(i)*time.Minute + 30*time.Second))
		if err != nil || st[model.Env]["k7"].Get("v") != fmt.Sprint(i) {
			t.Errorf("第 %d 份: %v %v", i, st[model.Env]["k7"], err)
		}
	}
}

func TestConcurrentCommit(t *testing.T) {
	s := open(t)
	commit(t, s, 0, model.State{model.Env: items("a", "0")})
	s2, err := Open(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	var wg sync.WaitGroup
	for i, st := range []*Store{s, s2, s, s2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 10 {
				now := time.Now()
				_, err := st.Commit(Collected{Started: now, Done: now, State: model.State{model.Env: items("a", fmt.Sprint(i, j))}}, nil)
				if err != nil && !errors.Is(err, ErrStale) {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	cs, err := s.Changes(t0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(cs); i++ { // 每条的旧值必须接上一条的新值
		if cs[i].Old.Get("v") != cs[i-1].New.Get("v") {
			t.Fatal("变化没有首尾相接")
		}
	}
}

func TestAttributionReplace(t *testing.T) {
	s := open(t)
	commit(t, s, 0, model.State{model.Env: items()})
	c := commit(t, s, 1, model.State{model.Env: items("a", "1")})[0]
	for _, name := range []string{"x", "y"} {
		err := s.SaveAttributions([]Attribution{{ChangeID: c.ID, Exact: t0, Body: name, Evidence: []Evidence{{Source: name, Score: 1}}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	m, err := s.AttributionBodies(t0)
	if err != nil || string(m[c.ID]) != `"y"` {
		t.Error(m, err)
	}
	cs, _ := s.Changes(t0)
	if !cs[0].Exact.Equal(t0) {
		t.Error("应带上精确时间")
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM evidence`).Scan(&n)
	if n != 1 {
		t.Error("证据应被替换:", n)
	}
	k1, _ := s.Secret()
	k2, _ := s.Secret()
	if len(k1) != 32 || !reflect.DeepEqual(k1, k2) {
		t.Error("密钥应固定")
	}
}
