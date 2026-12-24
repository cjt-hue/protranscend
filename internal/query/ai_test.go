package query

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
)

func TestDiffLines(t *testing.T) {
	got := DiffLines("a\r\nb\r\nc\r\nd\r\n", "a\nx\nc\nd\ne\n")
	if want := []string{"- b", "+ x", "+ e"}; !reflect.DeepEqual(got, want) {
		t.Error(got)
	}
	if DiffLines("a\n", "a") != nil {
		t.Error("只差结尾换行不算")
	}
}

func TestAIList(t *testing.T) {
	now := time.Now()
	it := func(v string) *model.Item { return &model.Item{Attrs: map[string]string{"name": "Path", "value": v}} }
	many := strings.Repeat(`C:\d;`, 3) + `C:\1;C:\2;C:\3;C:\4;C:\5;C:\6;C:\7`
	d := &DB{Now: now, First: now.Add(-time.Hour), Changes: []*model.Change{
		{ID: 1, At: now.Add(-3 * time.Minute), Category: model.Env, Key: `user\PATH`, Kind: model.Modified, Old: it(many), New: it(`C:\new`)},
		{ID: 2, At: now.Add(-2 * time.Minute), Category: model.Env, Key: `user\X`, Kind: model.Added, New: it("1")},
		{ID: 3, At: now.Add(-1 * time.Minute), Category: model.Env, Key: `user\PATH`, Kind: model.Modified, Old: it(`C:\new`), New: it(many), Extra: map[string]string{"revert": "1"}},
	}, Results: map[int64]*attribute.Result{
		1: {Source: "setx.exe", Level: attribute.High, Agent: &attribute.Agent{Name: "Claude Code", Session: "s", Project: `C:\p`, Level: attribute.High, Command: "setx PATH C:\\new"}},
		2: {Level: attribute.Unknown, Agent: &attribute.Agent{Name: "Claude Code", Session: "s", Level: attribute.Unknown}},
	}}
	a := d.AI(now.Add(-time.Hour), "claude")
	if len(a.Sessions) != 1 || len(a.Sessions[0].Entries) != 1 || len(a.Possible) != 1 {
		t.Fatalf("%+v", a)
	}
	s := AIText(d, a, now.Add(-time.Hour), false)
	for _, want := range []string{"Claude Code，在 C:\\p", "#1 用户 PATH", "少了 10 个", "改之前：C:\\d", "setx PATH", "已经撤销", "没有证据"} {
		if !strings.Contains(s, want) {
			t.Errorf("缺少 %q：\n%s", want, s)
		}
	}
	if sure, _ := d.Match("claude"); len(sure) != 1 || sure[0].Change.ID != 1 {
		t.Errorf("%+v", sure)
	}
}
