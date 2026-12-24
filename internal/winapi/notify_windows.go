package winapi

import (
	"context"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// WatchKey 是一个需要监听的注册表位置。
type WatchKey struct {
	Hive      registry.Key
	Path      string
	Subtree   bool
	NamesOnly bool // 只关心子键增减，忽略值的变化
}

// WatchRegistry 在任何一个位置变化时调用 changed，直到 ctx 结束。
//
// 通知是一次性的，所以收到后先重新登记、再调用 changed；这样处理期间发生的变化不会漏掉。
// 键被删除后通知会失效，因此把打不开或失效的键留到 reopen 触发时重试。
func WatchRegistry(ctx context.Context, keys []WatchKey, reopen <-chan struct{}, changed func(path string)) error {
	type watched struct {
		WatchKey
		handle registry.Key
		event  windows.Handle
	}
	wake, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(wake)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-ctx.Done():
				windows.SetEvent(wake)
				return
			case <-reopen:
				windows.SetEvent(wake)
			case <-done:
				return
			}
		}
	}()

	list := make([]*watched, len(keys))
	for i, k := range keys {
		ev, err := windows.CreateEvent(nil, 0, 0, nil)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(ev)
		list[i] = &watched{WatchKey: k, event: ev}
	}
	arm := func(w *watched) {
		if w.handle == 0 {
			h, err := registry.OpenKey(w.Hive, w.Path, registry.NOTIFY)
			if err != nil {
				return
			}
			w.handle = h
		}
		filter := uint32(windows.REG_NOTIFY_CHANGE_NAME)
		if !w.NamesOnly {
			filter |= windows.REG_NOTIFY_CHANGE_LAST_SET
		}
		if windows.RegNotifyChangeKeyValue(windows.Handle(w.handle), w.Subtree, filter|windows.REG_NOTIFY_THREAD_AGNOSTIC, w.event, true) != nil {
			w.handle.Close()
			w.handle = 0
		}
	}
	defer func() {
		for _, w := range list {
			if w.handle != 0 {
				w.handle.Close()
			}
		}
	}()

	handles := []windows.Handle{wake}
	for _, w := range list {
		arm(w)
		handles = append(handles, w.event)
	}
	for {
		n, err := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if n == windows.WAIT_OBJECT_0 {
			for _, w := range list {
				if w.handle == 0 {
					arm(w)
				}
			}
			continue
		}
		w := list[n-windows.WAIT_OBJECT_0-1]
		arm(w)
		changed(w.Path)
	}
}
