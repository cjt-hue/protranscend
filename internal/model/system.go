package model

import (
	"net/netip"
	"time"
)

// 采集、分析和存储都要用到的几种数据。放在这里，分析层就不用依赖系统层和数据库。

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

// Launch 是系统日志里的一次进程启动。
type Launch struct {
	GUID        string    `json:"guid"`
	Parent      string    `json:"parent"`
	PID         int       `json:"pid"`
	Image       string    `json:"image"`
	Command     string    `json:"cmd"` // 已脱敏
	Company     string    `json:"company,omitempty"`
	ParentImage string    `json:"parentImage,omitempty"`
	Started     time.Time `json:"started"`
}

// Write 是系统日志里的一次注册表写入或文件创建。
type Write struct {
	Record uint64    `json:"record"`
	At     time.Time `json:"at"`
	GUID   string    `json:"guid"`
	Image  string    `json:"image"`
	Target string    `json:"target"` // 小写
	File   bool      `json:"file,omitempty"`
}
