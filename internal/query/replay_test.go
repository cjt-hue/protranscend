package query

import (
	"compress/gzip"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
)

// TestReplay 回放在测试机上真实制造过的故障，防止修好的问题又出现。
// 样本由 test/fixture 导出。它只能说明旧故障还查得出来，不能说明对新故障也准。
func TestReplay(t *testing.T) {
	files, err := filepath.Glob("testdata/replay/*.json.gz")
	if err != nil || len(files) == 0 {
		t.Skip("还没有样本")
	}
	for _, f := range files {
		t.Run(strings.TrimSuffix(filepath.Base(f), ".json.gz"), func(t *testing.T) {
			r, err := os.Open(f)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			z, err := gzip.NewReader(r)
			if err != nil {
				t.Fatal(err)
			}
			var x struct {
				Query, Name, Expect string
				State               model.State
				Changes             []*model.Change
			}
			if err := json.NewDecoder(z).Decode(&x); err != nil {
				t.Fatal(err)
			}
			d := &DB{Now: time.Now(), State: x.State, Changes: x.Changes, Results: map[int64]*attribute.Result{}}
			var got []string
			if x.Query == "cmd" {
				if a := d.Cmd(x.Name, ""); len(a.Steps) > 0 {
					for _, e := range a.Steps[0].Causes {
						got = append(got, e.Change.Key)
					}
				}
			} else if a, err := d.Ext(x.Name); err == nil && len(a.Steps) > 0 {
				got = append(got, a.Steps[0].Change.Key)
			}
			if len(got) == 0 {
				t.Fatal("没有找到原因")
			}
			// 样本里的期望值用 * 代表任意前缀。
			if ok, _ := path.Match(strings.ReplaceAll(strings.ToLower(x.Expect), `\`, "/"), strings.ReplaceAll(strings.ToLower(got[0]), `\`, "/")); !ok && !strings.HasSuffix(strings.ToLower(got[0]), strings.TrimPrefix(strings.ToLower(x.Expect), "*")) {
				t.Errorf("第一个原因是 %s，应为 %s", got[0], x.Expect)
			}
			for _, k := range got {
				if strings.Contains(k, "noise") {
					t.Errorf("混进了无关的改动 %s", k)
				}
			}
		})
	}
}
