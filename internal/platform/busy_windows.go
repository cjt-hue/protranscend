package platform

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	rstrtmgr        = windows.NewLazySystemDLL("rstrtmgr.dll")
	procRmStart     = rstrtmgr.NewProc("RmStartSession")
	procRmRegister  = rstrtmgr.NewProc("RmRegisterResources")
	procRmGetList   = rstrtmgr.NewProc("RmGetList")
	procRmEnd       = rstrtmgr.NewProc("RmEndSession")
	errSharing      = windows.ERROR_SHARING_VIOLATION
	errUserMapped   = windows.ERROR_USER_MAPPED_FILE
	errLockViolated = windows.ERROR_LOCK_VIOLATION
)

// rmProcess 对应 RM_PROCESS_INFO。
type rmProcess struct {
	PID         uint32
	Started     windows.Filetime
	App         [256]uint16
	Service     [64]uint16
	Type        int32
	Status      uint32
	Session     uint32
	Restartable int32
}

// lockedBy 用系统的重启管理器找出占用文件的程序。只查询，不会关闭它们。
func lockedBy(path string) []string {
	var h uint32
	var key [33]uint16
	if r, _, _ := procRmStart.Call(uintptr(unsafe.Pointer(&h)), 0, uintptr(unsafe.Pointer(&key[0]))); r != 0 {
		return nil
	}
	defer procRmEnd.Call(uintptr(h))
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil
	}
	if r, _, _ := procRmRegister.Call(uintptr(h), 1, uintptr(unsafe.Pointer(&p)), 0, 0, 0, 0); r != 0 {
		return nil
	}
	list := make([]rmProcess, 16)
	need, n, why := uint32(0), uint32(len(list)), uint32(0)
	if r, _, _ := procRmGetList.Call(uintptr(h), uintptr(unsafe.Pointer(&need)), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&list[0])), uintptr(unsafe.Pointer(&why))); r != 0 {
		return nil
	}
	var out []string
	for _, x := range list[:min(int(n), len(list))] {
		out = append(out, fmt.Sprintf("%s（进程号 %d）", windows.UTF16ToString(x.App[:]), x.PID))
	}
	return out
}

// ExplainBusy 在文件被占用时补充是谁占用的，由用户自己决定要不要关闭。
func ExplainBusy(err error, path string) error {
	var no syscall.Errno
	if err == nil || path == "" || !errors.As(err, &no) || no != errSharing && no != errUserMapped && no != errLockViolated && no != windows.ERROR_ACCESS_DENIED {
		return err
	}
	who := lockedBy(path)
	if len(who) == 0 {
		return err
	}
	return fmt.Errorf("文件正被 %s 使用，请先关闭它再试（%w）", strings.Join(who, "、"), err)
}

// RebootPending 列出要等重启才会完成的更新和文件替换。
func RebootPending() []string {
	var out []string
	for _, x := range [][2]string{
		{`SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`, "Windows 组件更新"},
		{`SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired`, "Windows 更新"},
	} {
		if k, err := registry.OpenKey(registry.LOCAL_MACHINE, x[0], registry.QUERY_VALUE); err == nil {
			k.Close()
			out = append(out, x[1])
		}
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager`, registry.QUERY_VALUE)
	if err != nil {
		return out
	}
	defer k.Close()
	list, _, err := k.GetStringsValue("PendingFileRenameOperations")
	if err != nil {
		return out
	}
	return append(out, pendingRenames(list)...)
}
