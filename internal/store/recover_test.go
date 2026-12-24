package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/model"
)

func TestRecover(t *testing.T) {
	p := filepath.Join(t.TempDir(), "w.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(v string, at time.Time) {
		st := model.State{model.Env: model.Items{}}
		st[model.Env].Add(`user\A`, map[string]string{"value": v})
		if _, err := s.Commit(Collected{Started: at, Done: at, State: st}, nil); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	commit("1", now)
	if err := s.maintain(now); err != nil { // 有了内容，做一次备份
		t.Fatal(err)
	}
	s.SetMeta("checked", "")
	if err := s.maintain(now); err != nil {
		t.Fatal(err)
	}
	commit("2", now.Add(time.Second))
	s.Close()
	for _, garbage := range []string{"not a database at all, definitely", ""} {
		os.Remove(p + "-wal")
		os.Remove(p + "-shm")
		if garbage == "" {
			b, _ := os.ReadFile(p)
			for i := 100; i < len(b); i++ { // 文件头完好，内容损坏
				b[i] = 0x5a
			}
			garbage = string(b)
		}
		if err := os.WriteFile(p, []byte(garbage), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err = Open(p)
		if err != nil || s.Recovered == "" {
			t.Fatal(err)
		}
		st, err := s.StateAt(now.Add(time.Hour))
		if err != nil || st.Find(model.Env, `user\A`).Get("value") != "1" {
			t.Fatal(st, err)
		}
		if g, _ := s.Meta("gap"); g == "" {
			t.Error("应记下缺了哪段时间")
		}
		s.Close()
		time.Sleep(1100 * time.Millisecond) // 损坏文件的名称精确到秒
	}
	if m, _ := filepath.Glob(p + ".damaged-*"); len(m) < 2 {
		t.Error("损坏的文件应保留", m)
	}
}
