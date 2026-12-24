//go:build !windows

package platform

import (
	"context"
	"errors"

	"github.com/cjt-hue/protranscend/internal/engine"
)

var errWindows = errors.New("whodid 只能在 Windows 上运行")

// 以下占位实现只为让代码能在其他系统上编译和测试。

func System() (engine.System, error)                     { return engine.System{}, errWindows }
func DataDir() (string, error)                           { return "", errWindows }
func Processes() ([]Process, error)                      { return nil, errWindows }
func Listeners() ([]Socket, error)                       { return nil, errWindows }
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

func HomeDirs() []string { return nil }
