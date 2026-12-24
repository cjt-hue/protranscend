package attribute

import "testing"

func TestCertifiedDriverIsNotWindows(t *testing.T) {
	a := &analyzer{in: Input{WinDir: `C:\Windows`}}
	sys := []string{`C:\Windows\System32\drivers\x.sys`}
	if r := a.windows(&Result{}, sys, "Microsoft Windows"); r == nil || r.Source != WindowsSource {
		t.Error("系统自带的驱动应归给 Windows")
	}
	if r := a.windows(&Result{}, sys, "Microsoft Windows Hardware Compatibility Publisher"); r != nil {
		t.Error("只经过微软认证的第三方驱动不能归给 Windows")
	}
}
