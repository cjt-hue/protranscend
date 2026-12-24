package main

import (
	"github.com/cjt-hue/protranscend/internal/app"
	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/store"
)

func (a *cli) checkup(since string) error {
	return a.withStore(func(s *store.Store, sys engine.System) error {
		ans, from, now, err := a.core().Checkup(s, sys, since)
		if err != nil {
			return err
		}
		return a.print(ans, func() string { return app.CheckupText(ans, from, now, a.all) })
	})
}
