package app

import (
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/resolve"
)

func TestShadowed(t *testing.T) {
	now := time.Now()
	state := model.State{model.Env: model.Items{}, model.PathExe: model.Items{}}
	state[model.Env].Add(model.EnvKey(model.ScopeSystem, "PATH"), map[string]string{"value": `C:\new;C:\old`})
	for _, p := range []string{`C:\new\tool.exe`, `C:\old\tool.exe`, `C:\new\only.exe`} {
		state[model.PathExe].Add(resolve.ExeKey(p[:len(p)-len(model.WinBase(p))-1], model.WinBase(p)), map[string]string{"path": p})
	}
	old := &model.Item{Attrs: map[string]string{"value": `C:\old`}}
	c := &model.Change{ID: 1, At: now, After: now.Add(-time.Minute), Category: model.Env, Key: model.EnvKey(model.ScopeSystem, "PATH"),
		Kind: model.Modified, Old: old, New: state[model.Env][model.EnvKey(model.ScopeSystem, "PATH")]}
	d := &query.DB{Now: now, State: state, Changes: []*model.Change{c}, Results: map[int64]*attribute.Result{}}
	got := shadowed(d, now.Add(-24*time.Hour))
	if len(got) != 1 || got[0].Items[0] != `现在：C:\new\tool.exe` {
		t.Fatalf("%+v", got)
	}
	if got := shadowed(d, now.Add(time.Hour)); len(got) != 0 {
		t.Fatal("很久以前换的不该再报", got)
	}
}
