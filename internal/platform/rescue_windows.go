package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/cjt-hue/protranscend/internal/winapi"
)

// PATH 坏了、终端里打不出 whodid 时还要能打开它：
// 登记 App Paths，让 Win+R 不靠 PATH 就能找到；开始菜单里放一个“急救”入口。
const appPathKey = `Software\Microsoft\Windows\CurrentVersion\App Paths\` + mainExe

func rescueLink() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_Programs, 0)
	return filepath.Join(dir, "whodid 急救.lnk"), err
}

func addRescue(dir string) error {
	exe := filepath.Join(dir, mainExe)
	k, _, err := registry.CreateKey(registry.CURRENT_USER, appPathKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.SetStringValue("", exe); err != nil {
		return err
	}
	link, err := rescueLink()
	if err != nil {
		return err
	}
	if err := winapi.Shortcut(link, exe, "rescue"); err != nil {
		return fmt.Errorf("建开始菜单快捷方式: %w", err)
	}
	return nil
}

func removeRescue() error {
	if err := registry.DeleteKey(registry.CURRENT_USER, appPathKey); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	link, err := rescueLink()
	if err != nil {
		return err
	}
	if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
