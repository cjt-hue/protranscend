// Package sysmon 解析 Sysmon 日志，并提供本工具使用的 Sysmon 配置。
package sysmon

import (
	_ "embed"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/redact"
	"github.com/cjt-hue/protranscend/internal/store"
)

// Config 是只记录关键位置的 Sysmon 配置。
//
//go:embed config.xml
var Config string

// Channel 是 Sysmon 的日志通道。
const Channel = "Microsoft-Windows-Sysmon/Operational"

type rawEvent struct {
	System struct {
		EventID       int    `xml:"EventID"`
		EventRecordID uint64 `xml:"EventRecordID"`
	} `xml:"System"`
	Data []struct {
		Name  string `xml:"Name,attr"`
		Value string `xml:",chardata"`
	} `xml:"EventData>Data"`
}

// Parse 解析一条事件的 XML。不关心的事件两个返回值都是 nil。
func Parse(text string) (*store.Process, *store.Write, error) {
	var raw rawEvent
	if err := xml.Unmarshal([]byte(text), &raw); err != nil {
		return nil, nil, fmt.Errorf("解析 Sysmon 事件: %w", err)
	}
	d := make(map[string]string, len(raw.Data))
	for _, e := range raw.Data {
		if e.Value != "-" {
			d[e.Name] = e.Value
		}
	}
	at, err := time.Parse("2006-01-02 15:04:05.999", d["UtcTime"])
	if err != nil {
		return nil, nil, fmt.Errorf("事件 %d 的时间: %w", raw.System.EventRecordID, err)
	}
	switch raw.System.EventID {
	case 1:
		pid, _ := strconv.Atoi(d["ProcessId"])
		return &store.Process{
			GUID: d["ProcessGuid"], Parent: d["ParentProcessGuid"], PID: pid, Image: d["Image"],
			Command: redact.Command(d["CommandLine"]), Company: d["Company"], ParentImage: d["ParentImage"], Started: at,
		}, nil, nil
	case 11, 12, 13, 14:
		target := d["TargetObject"]
		file := raw.System.EventID == 11
		if file {
			target = d["TargetFilename"]
		}
		// 写入的内容（Details）可能含密钥，不保存；内容由快照负责。
		return nil, &store.Write{
			Record: raw.System.EventRecordID, At: at, GUID: d["ProcessGuid"], Image: d["Image"],
			Target: strings.ToLower(target), File: file,
		}, nil
	}
	return nil, nil, nil
}

// RecordID 取出事件编号，解析失败时返回 0。
func RecordID(text string) uint64 {
	const open, end = "<EventRecordID>", "</EventRecordID>"
	i := strings.Index(text, open)
	if i < 0 {
		return 0
	}
	rest := text[i+len(open):]
	j := strings.Index(rest, end)
	if j < 0 {
		return 0
	}
	n, _ := strconv.ParseUint(rest[:j], 10, 64)
	return n
}
