//go:build !windows

package platform

import (
	"context"
	"errors"
	"time"

	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/health"
	"github.com/cjt-hue/protranscend/internal/model"
)

var errWindows = errors.New("whodid 只能在 Windows 上运行")

// 以下占位实现只为让代码能在其他系统上编译和测试。

func System() (engine.System, error)                     { return engine.System{}, errWindows }
func DataDir() (string, error)                           { return "", errWindows }
func Processes() ([]model.Process, error)                { return nil, errWindows }
func Listeners() ([]model.Socket, error)                 { return nil, errWindows }
func CurrentPath() string                                { return "" }
func Notify(context.Context) (<-chan string, error)      { return nil, errWindows }
func WatchLock(context.Context) (context.Context, error) { return nil, errWindows }
func WatchRunning() bool                                 { return false }
func StopWatch() error                                   { return errWindows }
func Install(bool, func(string)) error                   { return errWindows }
func Uninstall(func(string)) error                       { return errWindows }
func SysmonOn(func(string)) (bool, error)                { return false, errWindows }
func SysmonOff(func(string)) error                       { return errWindows }
func SysmonState() string                                { return "" }

func HomeDirs() []string                                                { return nil }
func Unseal([]byte) ([]byte, error)                                     { return nil, errWindows }
func Interactive() error                                                { return errWindows }
func Restore(*model.Change, func(string) (string, error), string) error { return errWindows }

type Uninstaller struct{ Text string }

func FindUninstaller(string) (*Uninstaller, error) { return nil, errWindows }
func (*Uninstaller) Start(bool) error              { return errWindows }
func Remove(*model.Change, string) error           { return errWindows }

func ExplainBusy(err error, _ string) error      { return err }
func RebootPending() []string                    { return nil }
func Toast(string, string) error                 { return errWindows }
func Open(string) error                          { return errWindows }
func CreatePoint(string) (int, time.Time, error) { return 0, time.Time{}, errWindows }
func Agents() (map[string]string, error)         { return nil, errWindows }

func HealthEvents() ([]health.Event, time.Time, []string) { return nil, time.Time{}, nil }
func InstallDates(model.State) []health.Install           { return nil }
