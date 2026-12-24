package app

import (
	"os"

	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/report"
	"github.com/cjt-hue/protranscend/internal/store"
)

// Page 记录现在的状态并体检，然后把界面写到 path。
func (a App) Page(s *store.Store, sys engine.System, path string) error {
	ans, _, _, err := a.Checkup(s, sys, "90d")
	if err != nil {
		return err
	}
	d, err := Load(s)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := report.Write(f, report.Build(d, ans.Issues, ans.Problems, Probe().Listening)); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
