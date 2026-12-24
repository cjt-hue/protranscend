package collect

import (
	"encoding/binary"
	"strings"
)

// 这个文件里的解析函数不依赖 Windows，可以在任何系统上测试。

// parseHosts 解析 hosts 文件，返回 域名 → 地址。
func parseHosts(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		for _, h := range f[1:] {
			h = strings.ToLower(h)
			if out[h] == "" { // 同一域名写多次时，第一条生效
				out[h] = f[0]
			}
		}
	}
	return out
}

// parseFirewall 解析一条防火墙规则，例如 v2.33|Action=Allow|Active=TRUE|Dir=In|App=C:\x.exe|Name=X|。
func parseFirewall(s string) map[string]string {
	out := map[string]string{}
	for _, f := range strings.Split(s, "|") {
		if k, v, ok := strings.Cut(f, "="); ok {
			if out[k] != "" {
				v = out[k] + "," + v
			}
			out[k] = v
		}
	}
	return out
}

// parseWinHTTP 解析 WinHttpSettings：大小、计数、标志各 4 字节，然后是带长度的代理地址和例外列表。
func parseWinHTTP(b []byte) (server, bypass string) {
	if len(b) < 16 || binary.LittleEndian.Uint32(b[8:])&2 == 0 {
		return "", ""
	}
	next := func(at int) (string, int) {
		if at+4 > len(b) {
			return "", len(b)
		}
		n := int(binary.LittleEndian.Uint32(b[at:]))
		at += 4
		if n < 0 || n > len(b)-at {
			return "", len(b)
		}
		return string(b[at : at+n]), at + n
	}
	server, at := next(12)
	bypass, _ = next(at)
	return server, bypass
}

// parseDistInfo 从目录名取出 Python 包的名称和版本，例如 requests-2.32.0.dist-info。
func parseDistInfo(dir string) (name, version string, ok bool) {
	base, found := strings.CutSuffix(dir, ".dist-info")
	if !found {
		return "", "", false
	}
	i := strings.LastIndexByte(base, '-')
	if i <= 0 {
		return "", "", false
	}
	return base[:i], base[i+1:], true
}

// parseExtension 从目录名取出编辑器扩展的编号和版本，例如 ms-python.python-2026.1.0-win32-x64。
func parseExtension(dir string) (id, version string, ok bool) {
	for i := 0; i < len(dir)-1; i++ {
		if dir[i] == '-' && dir[i+1] >= '0' && dir[i+1] <= '9' && strings.Contains(dir[i:], ".") {
			version, _, _ = strings.Cut(dir[i+1:], "-")
			return dir[:i], version, strings.Contains(dir[:i], ".")
		}
	}
	return "", "", false
}

// parseCrates 解析 cargo 的安装清单 .crates.toml：  "ripgrep 14.1.0 (registry+…)" = ["rg.exe"]
func parseCrates(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, `"`) {
			continue
		}
		q, _, _ := strings.Cut(line[1:], `"`)
		if f := strings.Fields(q); len(f) >= 2 {
			out[f[0]] = f[1]
		}
	}
	return out
}
