package files

import (
	"testing"
	"time"

	"github.com/cjt-hue/protranscend/internal/agent"
	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/store"
)

func TestGroup(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	mod := func(id int64, p string, mtime int) store.FileChange {
		return store.FileChange{ID: id, Path: p, After: t0, At: at(60), New: &store.File{Hash: "h", Mtime: at(mtime).UnixMicro()}}
	}
	cmds := []agent.Command{
		{Agent: "A", Session: "s1", Project: "/p", Start: at(10), End: at(10), File: "/p/Edit.go"},
		{Agent: "A", Session: "s1", Project: "/p", Start: at(20), End: at(25), Text: "rm gone.txt; make"},
	}
	gone := store.FileChange{ID: 2, Path: "/p/gone.txt", After: t0, At: at(60), Old: &store.File{Hash: "h"}}
	list, other := Group([]store.FileChange{mod(1, "/p/edit.go", 10), gone, mod(3, "/p/out.bin", 22), mod(4, "/p/mine.txt", 40), mod(5, "/q/x", 22)}, cmds)
	if len(list) != 1 || len(list[0].Entries) != 3 || len(other) != 2 {
		t.Fatalf("%+v %+v", list, other)
	}
	for i, want := range []attribute.Level{attribute.High, attribute.Medium, attribute.Unknown} {
		if got := list[0].Entries[i].Level; got != want {
			t.Errorf("%d: %s", i, got)
		}
	}
	if n := len(list[0].Sure()); n != 2 {
		t.Error(n)
	}
}
