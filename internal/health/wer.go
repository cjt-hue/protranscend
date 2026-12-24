package health

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// ParseWER 解析 Windows 错误报告（Report.wer）。日志写满后旧的记录会丢，这些文件往往还在。
func ParseWER(b []byte) (Event, bool) {
	text := string(b)
	if len(b) > 2 && b[0] == 0xff && b[1] == 0xfe {
		u := make([]uint16, 0, len(b)/2)
		for i := 2; i+1 < len(b); i += 2 {
			u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
		}
		text = string(utf16.Decode(u))
	}
	f := map[string]string{}
	for _, l := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
			f[k] = v
		}
	}
	ticks, err := strconv.ParseInt(f["EventTime"], 10, 64)
	if err != nil || f["EventType"] == "" {
		return Event{}, false
	}
	at := time.Unix(ticks/1e7-11644473600, ticks%1e7*100)
	sig := func(i int) string { return f["Sig["+strconv.Itoa(i)+"].Value"] }
	switch t := f["EventType"]; t {
	case "APPCRASH", "BEX", "BEX64", "MoAppCrash", "MoBEX":
		o := 0
		if strings.HasPrefix(t, "Mo") { // 商店应用的第一项是包的全名
			o = 1
		}
		module := sig(o + 3)
		c := sig(o + 6)
		if strings.Contains(t, "BEX") {
			c = sig(o + 7)
		}
		return Event{Provider: "Application Error", ID: 1000, Level: 2, At: at, Data: []string{sig(o), sig(o + 1), "", module, "", "", c, "", "", "", f["AppPath"], ""}}, true
	case "AppHangB1", "AppHangXProcB1", "MoAppHang":
		o := 0
		if t == "MoAppHang" {
			o = 1
		}
		return Event{Provider: "Application Hang", ID: 1002, Level: 2, At: at, Data: []string{sig(o), sig(o + 1), "", "", "", f["AppPath"]}}, true
	case "CLR20r3":
		return Event{Provider: ".NET Runtime", ID: 1026, Level: 2, At: at, Data: []string{"Application: " + sig(0) + "\nException Info: " + sig(8)}}, true
	case "BlueScreen":
		return Event{Provider: "Microsoft-Windows-WER-SystemErrorReporting", ID: 1001, Level: 1, At: at, Data: []string{"0x" + strings.TrimPrefix(sig(0), "0x")}}, true
	case "LiveKernelEvent":
		return Event{Provider: "WER", Level: 2, At: at, Data: []string{"代码 " + sig(0), "驱动或硬件", ""}}, true
	}
	return Event{}, false // 其余多是微软收集的使用情况，不是错误
}

// Merge 加入错误报告里有、日志里没有的错误。
func Merge(events, reports []Event) []Event {
	seen := map[string][]time.Time{}
	key := func(e Event) string {
		if e.Provider == ".NET Runtime" {
			a, _ := netCrash(e.at(0))
			return strings.ToLower(a)
		}
		if e.Provider == "Microsoft-Windows-WER-SystemErrorReporting" {
			return "bsod"
		}
		return strings.ToLower(e.at(0))
	}
	for _, e := range events {
		seen[key(e)] = append(seen[key(e)], e.At)
	}
next:
	for _, r := range reports {
		k, gap := key(r), 2*time.Minute
		if k == "bsod" {
			gap = 15 * time.Minute
		}
		for _, t := range seen[k] {
			if d := r.At.Sub(t); d > -gap && d < gap {
				continue next
			}
		}
		seen[k] = append(seen[k], r.At)
		events = append(events, r)
	}
	return events
}
