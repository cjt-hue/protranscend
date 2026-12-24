package winapi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSystem(t *testing.T) {
	t.Setenv("PATH", "")
	for _, n := range []string{"cmd", "msiexec.exe", "netsh", "ping", "reg.exe", "sc.exe", "schtasks", "powershell"} {
		p := System(n)
		if _, err := os.Stat(p); !filepath.IsAbs(p) || err != nil {
			t.Errorf("%s → %s: %v", n, p, err)
		}
	}
	if got := System("npm"); got != "npm" {
		t.Errorf("npm → %s", got)
	}
}
