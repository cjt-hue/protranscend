// Package platform 把引擎需要的能力接到真实的操作系统上。
package platform

import (
	"net/netip"
	"time"
)

// Process 是一个正在运行的进程。
type Process struct {
	PID, Parent uint32
	Name, Path  string
	Started     time.Time
	Services    []string // 由它承载的服务
}

// Socket 是一个被占用的端口。
type Socket struct {
	Proto string
	Local netip.AddrPort
	PID   uint32
}
