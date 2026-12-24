package store

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"modernc.org/sqlite"
)

const checkEvery = 24 * time.Hour

var errDamaged = errors.New("数据库已损坏")

// Open 打开或新建数据库。每天检查一次完整性并备份；发现损坏时保留损坏的文件，从备份恢复。
//
// 丢掉的历史没法重新造出来，所以会记下缺了哪段时间。
func Open(path string) (*Store, error) {
	s, err := openDB(path)
	if err == nil {
		if err = s.maintain(time.Now()); err == nil {
			return s, nil
		}
		s.Close()
	}
	if !damaged(err) {
		return nil, err
	}
	now := time.Now()
	old := path + ".damaged-" + now.Format("20060102-150405")
	if err := os.Rename(path, old); err != nil {
		return nil, fmt.Errorf("数据库已损坏，但文件正被占用。请先运行 whodid uninstall 停止后台记录，再试一次: %w", err)
	}
	for _, x := range []string{"-wal", "-shm"} { // 不能让新库读到旧库的日志
		if err := os.Rename(path+x, old+x); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	msg := "数据库损坏，又没有可用的备份，只能重新开始记录"
	if fi, err := os.Stat(path + ".bak"); err == nil {
		b, err := os.ReadFile(path + ".bak")
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return nil, err
		}
		msg = fmt.Sprintf("数据库损坏过，已从 %s 的备份恢复；这之后到 %s 的记录丢失", fi.ModTime().Format("01-02 15:04"), now.Format("01-02 15:04"))
	}
	msg += "。损坏的文件保留在 " + old
	if s, err = openDB(path); err != nil {
		return nil, fmt.Errorf("恢复数据库: %w", err)
	}
	s.Recovered = msg
	if err := s.SetMeta("gap", msg); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func damaged(err error) bool {
	var e *sqlite.Error
	if errors.As(err, &e) {
		c := e.Code() & 0xff
		return c == 11 || c == 26 // SQLITE_CORRUPT、SQLITE_NOTADB
	}
	return errors.Is(err, errDamaged) || err != nil && strings.Contains(err.Error(), "malformed")
}

// maintain 距上次检查超过一天时检查完整性，通过后备份一份。
func (s *Store) maintain(now time.Time) error {
	v, err := s.Meta("checked")
	if err != nil {
		return err
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil && now.Sub(t) < checkEvery {
		return nil
	}
	var result string
	if err := s.db.QueryRow(`PRAGMA quick_check`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("%w: %s", errDamaged, result)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM snapshots`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return nil // 还没有内容，下次再备份
	}
	tmp := fmt.Sprintf("%s.bak-%d", s.path, os.Getpid())
	os.Remove(tmp)
	if _, err := s.db.Exec(`VACUUM INTO ?`, tmp); err != nil {
		os.Remove(tmp)
		return nil // 备份失败（例如磁盘满）不应妨碍正常使用，下次再试
	}
	if err := os.Rename(tmp, s.path+".bak"); err != nil {
		os.Remove(tmp)
		return nil
	}
	return s.SetMeta("checked", now.UTC().Format(time.RFC3339))
}
