package collect

import (
	"strings"

	"golang.org/x/sys/windows/registry"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/model"
)

const installerData = `SOFTWARE\Microsoft\Windows\CurrentVersion\Installer\UserData`

// fillMSIDirs 为没写安装目录的 MSI 软件（Node.js、Go、PowerShell 等）补上目录。
//
// Windows Installer 为每个组件记录了文件位置。全部扫描一遍要一两秒，
// 所以结果随软件条目保存，只有出现新的 MSI 软件时才重新扫描。
func fillMSIDirs(now, prev model.Items) {
	want := map[string]*model.Item{} // 压缩写法的产品编号 → 软件
	for key, it := range now {
		id := key[strings.LastIndexByte(key, '\\')+1:]
		if len(id) != 38 || id[0] != '{' || len(attribute.InstallDirs(it)) > 0 {
			continue
		}
		if p := prev[key]; p != nil && p.Get("version") == it.Get("version") {
			if d := p.Get("msidir"); d != "" {
				it.Attrs["msidir"] = d
			}
			continue
		}
		want[packGUID(id)] = it
	}
	if len(want) == 0 {
		return
	}
	counts := map[string]map[string]int{}
	common := map[string]string{} // 全部文件共同的上级目录
	users, err := registry.OpenKey(registry.LOCAL_MACHINE, installerData, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return
	}
	defer users.Close()
	sids, _ := users.ReadSubKeyNames(-1)
	for _, sid := range sids {
		// 读不到其他用户的数据是正常的。
		_ = each(root{registry.LOCAL_MACHINE, "", installerData + `\` + sid + `\Components`}, func(_ string, k registry.Key) {
			products, err := k.ReadValueNames(-1)
			if err != nil {
				return
			}
			for _, p := range products {
				if want[strings.ToUpper(p)] == nil {
					continue
				}
				// 以“数字:”开头的是注册表位置，不是文件。
				path := strings.Replace(str(k, p), "?", "", 1)
				if len(path) < 4 || path[1] != ':' || path[2] != '\\' {
					continue
				}
				if d := programDir(path); d != "" {
					if old, ok := common[strings.ToUpper(p)]; ok {
						common[strings.ToUpper(p)] = commonDir(old, model.WinDir(path))
					} else {
						common[strings.ToUpper(p)] = model.WinDir(path)
					}
					m := counts[strings.ToUpper(p)]
					if m == nil {
						m = map[string]int{}
						counts[strings.ToUpper(p)] = m
					}
					m[d]++
				}
			}
		})
	}
	for p, m := range counts {
		best := ""
		for d, n := range m {
			if n > m[best] || n == m[best] && d < best {
				best = d
			}
		}
		// 装在更深的位置时（例如 D:\工具\7-Zip），共同的上级目录更准确。
		if d := common[p]; model.Within(d, best) && attribute.Specific(d, WinDir()) {
			best = d
		}
		want[p].Attrs["msidir"] = best
	}
}

// packGUID 把 {12345678-1234-1234-1234-123456789012} 转成 Windows Installer 的压缩写法。
func packGUID(s string) string {
	s = strings.ToUpper(strings.ReplaceAll(strings.Trim(s, "{}"), "-", ""))
	if len(s) != 32 {
		return ""
	}
	var b strings.Builder
	rev := func(from, n int) {
		for i := from + n - 1; i >= from; i-- {
			b.WriteByte(s[i])
		}
	}
	rev(0, 8)
	rev(8, 4)
	rev(12, 4)
	for i := 16; i < 32; i += 2 {
		rev(i, 2)
	}
	return b.String()
}

// programDir 取出软件自己的那一层目录，例如 C:\Program Files\nodejs\node.exe → C:\Program Files\nodejs。
func programDir(path string) string {
	parts := strings.Split(path, `\`)
	for n := 2; n < len(parts); n++ { // 不含文件名
		if d := strings.Join(parts[:n], `\`); attribute.Specific(d, WinDir()) {
			return d
		}
	}
	return ""
}

// commonDir 返回两个目录共同的上级目录。
func commonDir(a, b string) string {
	x, y := strings.Split(a, `\`), strings.Split(b, `\`)
	n := 0
	for n < len(x) && n < len(y) && strings.EqualFold(x[n], y[n]) {
		n++
	}
	return strings.Join(x[:n], `\`)
}
