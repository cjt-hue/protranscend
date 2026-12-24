package winapi

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"sort"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Process 是一个正在运行的进程。权限不足时 Path 为空。
type Process struct {
	PID, Parent uint32
	Name, Path  string
	Started     time.Time
}

// Processes 列出正在运行的进程。
func Processes() ([]Process, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	var out []Process
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		p := Process{PID: e.ProcessID, Parent: e.ParentProcessID, Name: windows.UTF16ToString(e.ExeFile[:])}
		if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, p.PID); err == nil {
			buf := make([]uint16, windows.MAX_LONG_PATH)
			n := uint32(len(buf))
			if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) == nil {
				p.Path = windows.UTF16ToString(buf[:n])
			}
			var created, x, y, z windows.Filetime
			if windows.GetProcessTimes(h, &created, &x, &y, &z) == nil {
				p.Started = time.Unix(0, created.Nanoseconds())
			}
			windows.CloseHandle(h)
		}
		out = append(out, p)
	}
	if err != windows.ERROR_NO_MORE_FILES {
		return nil, err
	}
	return out, nil
}

// Socket 是一个被占用的端口。
type Socket struct {
	Proto string
	Local netip.AddrPort
	PID   uint32
}

var (
	iphlpapi                = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")
	procGetExtendedUdpTable = iphlpapi.NewProc("GetExtendedUdpTable")
)

// Listeners 列出监听中的 TCP 端口和已绑定的 UDP 端口。
func Listeners() ([]Socket, error) {
	const (
		tcpOwnerPIDListener = 3
		udpOwnerPID         = 1
	)
	var out []Socket
	for _, t := range []struct {
		proc          *windows.LazyProc
		proto         string
		family, class uintptr
		row           int
		addr, port    int // 行内偏移
		pid           int
		v6            bool
	}{
		{procGetExtendedTcpTable, "TCP", windows.AF_INET, tcpOwnerPIDListener, 24, 4, 8, 20, false},
		{procGetExtendedTcpTable, "TCP", windows.AF_INET6, tcpOwnerPIDListener, 56, 0, 20, 52, true},
		{procGetExtendedUdpTable, "UDP", windows.AF_INET, udpOwnerPID, 12, 0, 4, 8, false},
		{procGetExtendedUdpTable, "UDP", windows.AF_INET6, udpOwnerPID, 28, 0, 20, 24, true},
	} {
		buf := make([]byte, 16<<10)
		for {
			n := uint32(len(buf))
			r, _, _ := t.proc.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)), 0, t.family, t.class, 0)
			if r == uintptr(windows.ERROR_INSUFFICIENT_BUFFER) { // 查询期间表可能变大，所以循环
				buf = make([]byte, n+4096)
				continue
			}
			if r != 0 {
				return nil, fmt.Errorf("查询 %s 端口: %w", t.proto, windows.Errno(r))
			}
			break
		}
		count := int(binary.LittleEndian.Uint32(buf))
		for i := range count {
			row := buf[4+i*t.row:][:t.row]
			var a netip.Addr
			if t.v6 {
				a = netip.AddrFrom16([16]byte(row[t.addr:][:16]))
			} else {
				a = netip.AddrFrom4([4]byte(row[t.addr:][:4]))
			}
			out = append(out, Socket{Proto: t.proto, PID: binary.LittleEndian.Uint32(row[t.pid:]),
				Local: netip.AddrPortFrom(a, binary.BigEndian.Uint16(row[t.port:]))})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Local.Port() < out[j].Local.Port() })
	return out, nil
}

// ServicesByPID 返回每个进程承载的服务名，用来说明 svchost.exe 具体在做什么。
func ServicesByPID() (map[uint32][]string, error) {
	mgr, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return nil, err
	}
	defer windows.CloseServiceHandle(mgr)
	buf := make([]uint64, 32<<10) // 256 KB，按 8 字节对齐
	for {
		var need, count uint32
		size := uint32(len(buf) * 8)
		err := windows.EnumServicesStatusEx(mgr, windows.SC_ENUM_PROCESS_INFO, windows.SERVICE_WIN32, windows.SERVICE_ACTIVE,
			(*byte)(unsafe.Pointer(&buf[0])), size, &need, &count, nil, nil)
		if err == windows.ERROR_MORE_DATA {
			buf = make([]uint64, (size+need)/8+1)
			continue
		}
		if err != nil {
			return nil, err
		}
		out := map[uint32][]string{}
		for _, s := range unsafe.Slice((*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(&buf[0])), count) {
			pid := s.ServiceStatusProcess.ProcessId
			out[pid] = append(out[pid], windows.UTF16PtrToString(s.ServiceName))
		}
		return out, nil
	}
}
