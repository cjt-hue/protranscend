package collect

import (
	"encoding/binary"
	"reflect"
	"testing"
)

func TestParseHosts(t *testing.T) {
	got := parseHosts("# 注释\r\n127.0.0.1 localhost # x\r\n0.0.0.0\tA.com b.com\r\n1.1.1.1 a.com\r\n")
	if want := map[string]string{"localhost": "127.0.0.1", "a.com": "0.0.0.0", "b.com": "0.0.0.0"}; !reflect.DeepEqual(got, want) {
		t.Error(got)
	}
}

func TestParseWinHTTP(t *testing.T) {
	str := func(s string) []byte { return append(binary.LittleEndian.AppendUint32(nil, uint32(len(s))), s...) }
	head := []byte{0x28, 0, 0, 0, 0, 0, 0, 0, 3, 0, 0, 0}
	b := append(append(head, str("127.0.0.1:7890")...), str("<local>")...)
	if s, by := parseWinHTTP(b); s != "127.0.0.1:7890" || by != "<local>" {
		t.Error(s, by)
	}
	b[8] = 1
	if s, _ := parseWinHTTP(b); s != "" {
		t.Error("直连时不应有代理")
	}
	for i := range b { // 数据不完整时不能崩溃
		b[8] = 3
		parseWinHTTP(b[:i])
	}
}

func TestParseNames(t *testing.T) {
	if n, v, _ := parseDistInfo("typing_extensions-4.12.2.dist-info"); n != "typing_extensions" || v != "4.12.2" {
		t.Error(n, v)
	}
	if n, v, _ := parseExtension("ms-python.python-2026.1.0-win32-x64"); n != "ms-python.python" || v != "2026.1.0" {
		t.Error(n, v)
	}
	if _, _, ok := parseExtension("extensions.json"); ok {
		t.Error("不是扩展")
	}
	if got := parseCrates("[v1]\n\"ripgrep 14.1.0 (registry+https://x)\" = [\"rg.exe\"]\n"); got["ripgrep"] != "14.1.0" {
		t.Error(got)
	}
	f := parseFirewall(`v2.33|Action=Allow|Active=TRUE|Dir=In|App=C:\x.exe|Name=X|LPort=80|LPort=81|`)
	if f["Name"] != "X" || f["LPort"] != "80,81" {
		t.Error(f)
	}
}
