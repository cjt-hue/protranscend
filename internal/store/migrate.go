package store

import (
	"database/sql"
	"fmt"
)

// migrations 按顺序记录数据库结构的每一次变化，已经做过几步记在 user_version 里。
// 要改表结构时在末尾追加一步，不要改前面的。
var migrations = []string{
	schema + fileSchema, // 1：最初的结构。早期版本建的库版本号是 0，重新执行一遍没有影响
}

func migrate(db *sql.DB, steps []string) error {
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v == len(steps) {
		return nil
	}
	// 事务一开始就取得写锁，两个进程同时升级时后一个会等前一个做完，所以要在事务里再读一次版本。
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v > len(steps) {
		return fmt.Errorf("数据库是更新版本的 whodid 写的（结构版本 %d，这个程序只认识到 %d），请换用新版本", v, len(steps))
	}
	for i := v; i < len(steps); i++ {
		if _, err := tx.Exec(steps[i]); err != nil {
			return fmt.Errorf("升级数据库到版本 %d: %w", i+1, err)
		}
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, len(steps))); err != nil {
		return err
	}
	return tx.Commit()
}
