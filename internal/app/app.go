// Package app 是命令行和 AI 接口背后的业务流程：记录、撤销、体检、还原点。
// 它不解析命令行参数，也不直接读键盘。
package app

import (
	"fmt"
	"io"
	"time"

	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/query"
	"github.com/cjt-hue/protranscend/internal/store"
)

// App 带着输出位置：Out 给正常结果，Warn 给提示。
type App struct {
	Out, Warn io.Writer
}

// Load 读出查询需要的全部记录。
func Load(s *store.Store) (*query.DB, error) { return query.Load(s, time.Now()) }

// Snap 记录一次现在的状态。
func (a App) Snap(s *store.Store, sys engine.System, reason string) (*engine.Outcome, error) {
	o, err := engine.New(s, sys).Snap(reason)
	if err != nil {
		return nil, err
	}
	for _, w := range o.Warnings {
		fmt.Fprintln(a.Warn, "注意：", w)
	}
	return o, nil
}
