package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigrate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	version := func() (v int) {
		if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return
	}
	// 早期版本建的库：有表和数据，版本号是 0。
	if _, err := db.Exec(schema + fileSchema + `INSERT INTO meta VALUES('old','1');`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(db, migrations); err != nil || version() != len(migrations) {
		t.Fatal(err, version())
	}
	next := append(append([]string{}, migrations...), `ALTER TABLE marks ADD COLUMN note TEXT`)
	if err := migrate(db, next); err != nil || version() != len(next) {
		t.Fatal(err, version())
	}
	var v string
	if err := db.QueryRow(`SELECT v FROM meta WHERE k='old'`).Scan(&v); err != nil || v != "1" {
		t.Fatal("旧数据丢了", err)
	}
	if err := migrate(db, migrations); err == nil {
		t.Fatal("旧程序不应打开新结构的库")
	}
	// 某一步失败时版本号和结构都不变。
	if err := migrate(db, append(next, `ALTER TABLE marks ADD COLUMN x TEXT`, `错误`)); err == nil || version() != len(next) {
		t.Fatal(err, version())
	}
	if _, err := db.Exec(`SELECT x FROM marks`); err == nil {
		t.Fatal("失败的升级没有回退")
	}
}
