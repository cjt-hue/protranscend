package winapi

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	wevtapi       = windows.NewLazySystemDLL("wevtapi.dll")
	procEvtQuery  = wevtapi.NewProc("EvtQuery")
	procEvtNext   = wevtapi.NewProc("EvtNext")
	procEvtRender = wevtapi.NewProc("EvtRender")
	procEvtClose  = wevtapi.NewProc("EvtClose")
)

// 事件日志的常见错误。
var (
	ErrNoChannel = errors.New("日志通道不存在")
	ErrNoAccess  = errors.New("没有读取该日志的权限")
)

// ReadEvents 按 XPath 条件读取日志，把每条事件的 XML 交给 each；each 返回 false 时停止。
func ReadEvents(channel, query string, newestFirst bool, each func(xml string) bool) error {
	c, err := windows.UTF16PtrFromString(channel)
	if err != nil {
		return err
	}
	q, err := windows.UTF16PtrFromString(query)
	if err != nil {
		return err
	}
	const (
		channelPath = 0x1
		forward     = 0x100
		reverse     = 0x200
		renderXML   = 1
	)
	flags := uintptr(channelPath | forward)
	if newestFirst {
		flags = channelPath | reverse
	}
	h, _, e := procEvtQuery.Call(0, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(q)), flags)
	if h == 0 {
		switch e {
		case windows.ERROR_EVT_CHANNEL_NOT_FOUND:
			return ErrNoChannel
		case windows.ERROR_ACCESS_DENIED:
			return ErrNoAccess
		}
		return fmt.Errorf("查询日志: %w", e)
	}
	defer procEvtClose.Call(h)

	events := make([]uintptr, 64)
	buf := make([]uint16, 16<<10)
	for {
		var n uint32
		r, _, e := procEvtNext.Call(h, uintptr(len(events)), uintptr(unsafe.Pointer(&events[0])), windows.INFINITE, 0, uintptr(unsafe.Pointer(&n)))
		if r == 0 {
			if e == windows.ERROR_NO_MORE_ITEMS {
				return nil
			}
			return fmt.Errorf("读取日志: %w", e)
		}
		stop := false
		for _, ev := range events[:n] {
			if !stop {
				text, err := renderEvent(ev, renderXML, &buf)
				if err == nil && !each(text) {
					stop = true
				}
			}
			procEvtClose.Call(ev)
		}
		if stop {
			return nil
		}
	}
}

func renderEvent(ev, flag uintptr, buf *[]uint16) (string, error) {
	for {
		var used, props uint32
		r, _, e := procEvtRender.Call(0, ev, flag, uintptr(len(*buf)*2), uintptr(unsafe.Pointer(&(*buf)[0])),
			uintptr(unsafe.Pointer(&used)), uintptr(unsafe.Pointer(&props)))
		if r != 0 {
			return windows.UTF16ToString((*buf)[:used/2]), nil
		}
		if e != windows.ERROR_INSUFFICIENT_BUFFER {
			return "", e
		}
		*buf = make([]uint16, used/2+1)
	}
}
