package sysmon

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

const head = `<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Microsoft-Windows-Sysmon'/><EventID>%ID</EventID><EventRecordID>530</EventRecordID></System><EventData>`

func ev(id string, kv ...string) string {
	s := strings.Replace(head, "%ID", id, 1) + `<Data Name='UtcTime'>2026-12-24 11:38:54.944</Data>`
	for i := 0; i < len(kv); i += 2 {
		s += `<Data Name='` + kv[i] + `'>` + kv[i+1] + `</Data>`
	}
	return s + `</EventData></Event>`
}

func TestParse(t *testing.T) {
	p, _, err := Parse(ev("1", "ProcessGuid", "{a}", "ParentProcessGuid", "{b}", "ProcessId", "12", "Image", `C:\x.exe`,
		"CommandLine", `x.exe --token=abc123 &amp; y`, "Company", "-"))
	if err != nil || p.GUID != "{a}" || p.Parent != "{b}" || p.PID != 12 || p.Company != "" {
		t.Fatalf("%+v %v", p, err)
	}
	if strings.Contains(p.Command, "abc123") {
		t.Error("命令行没有脱敏:", p.Command)
	}
	if p.Started.UnixMilli()%1000 != 944 {
		t.Error("时间精度丢失")
	}
	_, w, err := Parse(ev("13", "ProcessGuid", "{a}", "TargetObject", `HKLM\System\X\ImagePath`, "Details", "secret"))
	if err != nil || w.Record != 530 || w.File || w.Target != `hklm\system\x\imagepath` {
		t.Fatalf("%+v %v", w, err)
	}
	_, w, _ = Parse(ev("11", "TargetFilename", `C:\A.exe`))
	if !w.File || w.Target != `c:\a.exe` {
		t.Errorf("%+v", w)
	}
	if p, w, err := Parse(ev("5")); p != nil || w != nil || err != nil {
		t.Error("其他事件应忽略")
	}
	if _, _, err := Parse("<bad"); err == nil {
		t.Error("坏数据应报错")
	}
}

func TestConfigWellFormed(t *testing.T) {
	d := xml.NewDecoder(strings.NewReader(Config))
	for {
		if _, err := d.Token(); err == io.EOF {
			return
		} else if err != nil {
			t.Fatal(err)
		}
	}
}
