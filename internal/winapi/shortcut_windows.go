package winapi

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"
)

// Shortcut 建一个快捷方式。直接用系统的 Unicode 接口：脚本里常用的 WScript.Shell
// 保存不了当前代码页以外的字符（例如英文系统上的中文文件名或用户名）。
func Shortcut(link, target, args string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// 这个线程已经按别的方式初始化过时照样可以用，但那时不该由这里撤销。
	if err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err == nil {
		defer ole.CoUninitialize()
	} else {
		var oe *ole.OleError
		if !errors.As(err, &oe) || oe.Code() != 1 && uint32(oe.Code()) != 0x80010106 { // S_FALSE、RPC_E_CHANGED_MODE
			return err
		}
		if oe.Code() == 1 {
			defer ole.CoUninitialize()
		}
	}
	unk, err := ole.CreateInstance(ole.NewGUID("{00021401-0000-0000-C000-000000000046}"), ole.NewGUID("{000214F9-0000-0000-C000-000000000046}"))
	if err != nil {
		return err
	}
	defer unk.Release()
	sl := unsafe.Pointer(unk)
	set := func(slot int, v string) error {
		p, err := windows.UTF16PtrFromString(v)
		if err != nil {
			return err
		}
		return call(sl, slot, uintptr(unsafe.Pointer(p)))
	}
	if err := set(20, target); err != nil { // IShellLinkW.SetPath
		return err
	}
	if err := set(11, args); err != nil { // IShellLinkW.SetArguments
		return err
	}
	iid := ole.NewGUID("{0000010B-0000-0000-C000-000000000046}") // IPersistFile
	var file unsafe.Pointer
	if err := call(sl, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&file))); err != nil {
		return err
	}
	defer call(file, 2)
	p, err := windows.UTF16PtrFromString(link)
	if err != nil {
		return err
	}
	return call(file, 6, uintptr(unsafe.Pointer(p)), 1) // IPersistFile.Save
}

// call 调用 COM 对象虚函数表里的第 slot 个方法。
func call(obj unsafe.Pointer, slot int, args ...uintptr) error {
	vtbl := *(**[32]uintptr)(obj)
	r, _, _ := syscall.SyscallN(vtbl[slot], append([]uintptr{uintptr(obj)}, args...)...)
	if slot != 2 && int32(r) < 0 { // Release 返回的是引用计数
		return fmt.Errorf("快捷方式接口返回 0x%08x", uint32(r))
	}
	return nil
}
