package app

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/cjt-hue/protranscend/internal/alert"
	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/platform"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/revert"
	"github.com/cjt-hue/protranscend/internal/store"
)

// Alert 在后台发现危险改动时记下来并弹出通知。
func (a App) Alert(s *store.Store, changes []*model.Change, logf io.Writer) {
	ports := Probe()
	type hit struct {
		c   *model.Change
		why string
	}
	var hits []hit
	for _, c := range changes {
		if why := alert.Danger(c, ports.Listening); why != "" {
			hits = append(hits, hit{c, why})
		}
	}
	if len(hits) == 0 {
		return
	}
	d, err := Load(s)
	if err != nil {
		fmt.Fprintf(logf, "提醒失败：%v\n", err)
		return
	}
	list, _ := Alerts(s)
	var texts []string
	for _, h := range hits {
		text := fmt.Sprintf("#%d %s：%s", h.c.ID, query.Describe(h.c), h.why)
		if r := d.Results[h.c.ID]; r != nil && r.Agent != nil && r.Agent.Level != attribute.Unknown {
			text += "（可能是 " + r.Agent.Name + " 改的）"
		}
		if revert.Supported(h.c) == nil {
			text += fmt.Sprintf("。要恢复，在终端运行 whodid revert %d", h.c.ID)
		}
		texts = append(texts, text)
		list = append(list, AlertRecord{time.Now(), h.c.ID, text})
		fmt.Fprintf(logf, "%s 提醒：%s\n", time.Now().Format("2006-01-02 15:04:05"), text)
	}
	b, _ := json.Marshal(list[max(0, len(list)-50):])
	if err := s.SetMeta("alerts", string(b)); err != nil {
		fmt.Fprintf(logf, "保存提醒失败：%v\n", err)
	}
	if off, _ := s.Meta("alerts:off"); off != "" {
		return
	}
	body := texts[0]
	if len(texts) > 1 {
		body += fmt.Sprintf("\n另外还有 %d 项，运行 whodid alerts 查看", len(texts)-1)
	}
	if err := platform.Toast("电脑上有一项危险改动", body); err != nil {
		fmt.Fprintf(logf, "弹出通知失败：%v\n", err)
	}
}

// AlertRecord 是一次提醒。
type AlertRecord struct {
	At   time.Time `json:"at"`
	ID   int64     `json:"id"`
	Text string    `json:"text"`
}

// Alerts 返回最近的提醒，新的在后。
func Alerts(s *store.Store) ([]AlertRecord, error) {
	v, err := s.Meta("alerts")
	if err != nil || v == "" {
		return nil, err
	}
	var out []AlertRecord
	return out, json.Unmarshal([]byte(v), &out)
}
