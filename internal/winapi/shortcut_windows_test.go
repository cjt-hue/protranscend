package winapi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestShortcut(t *testing.T) {
	link := filepath.Join(t.TempDir(), "急救 ☂.lnk")
	if err := Shortcut(link, os.Args[0], "rescue"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(link); err != nil || fi.Size() == 0 {
		t.Fatal(err)
	}
}
