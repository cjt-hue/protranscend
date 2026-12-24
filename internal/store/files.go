package store

import (
	"database/sql"
	"encoding/json"
	"time"
)

const fileSchema = `
CREATE TABLE IF NOT EXISTS folders(path TEXT PRIMARY KEY, seen INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS files(
	folder TEXT NOT NULL, path TEXT NOT NULL, hash TEXT NOT NULL, size INTEGER NOT NULL, mtime INTEGER NOT NULL,
	PRIMARY KEY(folder, path)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS file_changes(
	id INTEGER PRIMARY KEY, folder TEXT NOT NULL, path TEXT NOT NULL, after INTEGER NOT NULL, at INTEGER NOT NULL,
	old TEXT, new TEXT, revert INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS file_changes_path ON file_changes(path);
`

// File 是一个文件的某个版本。Hash 为空表示文件太大，没有保存内容。
type File struct {
	Path  string `json:"-"`
	Hash  string `json:"hash"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"` // 微秒
}

// FileChange 是一个文件在两次扫描之间的变化。
type FileChange struct {
	ID        int64     `json:"id"`
	Folder    string    `json:"-"`
	Path      string    `json:"path"`
	After, At time.Time // 发生在这两个时刻之间
	Old, New  *File
	Revert    bool `json:"revert,omitempty"` // 由撤销造成
}

// When 返回最接近实际发生时间的时刻。文件还在时，它的修改时间比扫描时间准确。
func (c FileChange) When() time.Time {
	if c.New != nil {
		if t := time.UnixMicro(c.New.Mtime); t.After(c.After) && t.Before(c.At) {
			return t
		}
	}
	return c.At
}

// Folders 返回受保护的文件夹。
func (s *Store) Folders() ([]string, error) {
	rows, err := s.db.Query(`SELECT path FROM folders ORDER BY path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) AddFolder(p string) error {
	_, err := s.db.Exec(`INSERT INTO folders(path,seen) VALUES(?,0)`, p)
	return err
}

// RemoveFolder 不再保护一个文件夹，并忘掉它的历史。
func (s *Store) RemoveFolder(p string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{`DELETE FROM folders WHERE path=?`, `DELETE FROM files WHERE folder=?`, `DELETE FROM file_changes WHERE folder=?`} {
		if _, err := tx.Exec(q, p); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Files 返回一个文件夹上次扫描时的全部文件，以及那次扫描的时间。
func (s *Store) Files(folder string) (map[string]File, time.Time, error) {
	var seen int64
	if err := s.db.QueryRow(`SELECT seen FROM folders WHERE path=?`, folder).Scan(&seen); err != nil {
		return nil, time.Time{}, err
	}
	rows, err := s.db.Query(`SELECT path,hash,size,mtime FROM files WHERE folder=?`, folder)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()
	out := map[string]File{}
	for rows.Next() {
		var f File
		if err := rows.Scan(&f.Path, &f.Hash, &f.Size, &f.Mtime); err != nil {
			return nil, time.Time{}, err
		}
		out[f.Path] = f
	}
	return out, time.UnixMilli(seen), rows.Err()
}

// SaveFiles 保存一次扫描的结果。扫描期间已有别的进程保存过更新的结果时放弃本次结果。
func (s *Store) SaveFiles(folder string, at time.Time, changes []FileChange, touched []File, record bool) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var seen int64
	if err := tx.QueryRow(`SELECT seen FROM folders WHERE path=?`, folder).Scan(&seen); err != nil {
		return 0, err
	}
	if len(changes) > 0 && record && seen != changes[0].After.UnixMilli() {
		return 0, nil
	}
	put := func(p string, f *File) error {
		if f == nil {
			_, err := tx.Exec(`DELETE FROM files WHERE folder=? AND path=?`, folder, p)
			return err
		}
		_, err := tx.Exec(`INSERT INTO files(folder,path,hash,size,mtime) VALUES(?,?,?,?,?)
			ON CONFLICT(folder,path) DO UPDATE SET hash=excluded.hash,size=excluded.size,mtime=excluded.mtime`, folder, p, f.Hash, f.Size, f.Mtime)
		return err
	}
	var reverting string
	if reverting, err = getMeta(tx, "files:reverting"); err != nil {
		return 0, err
	}
	for _, c := range changes {
		if record {
			if _, err := tx.Exec(`INSERT INTO file_changes(folder,path,after,at,old,new,revert) VALUES(?,?,?,?,?,?,?)`,
				folder, c.Path, c.After.UnixMilli(), at.UnixMilli(), fileJSON(c.Old), fileJSON(c.New), reverting != ""); err != nil {
				return 0, err
			}
		}
		if err := put(c.Path, c.New); err != nil {
			return 0, err
		}
	}
	for _, f := range touched {
		if err := put(f.Path, &f); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`UPDATE folders SET seen=? WHERE path=?`, at.UnixMilli(), folder); err != nil {
		return 0, err
	}
	return len(changes), tx.Commit()
}

func fileJSON(f *File) sql.NullString {
	if f == nil {
		return sql.NullString{}
	}
	b, _ := json.Marshal(f)
	return sql.NullString{String: string(b), Valid: true}
}

// FileChanges 返回某一时刻之后的文件变化，按发生顺序排列。
func (s *Store) FileChanges(since time.Time) ([]FileChange, error) {
	rows, err := s.db.Query(`SELECT id,folder,path,after,at,old,new,revert FROM file_changes WHERE at>? ORDER BY id`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileChange
	for rows.Next() {
		var c FileChange
		var after, at int64
		var o, n sql.NullString
		if err := rows.Scan(&c.ID, &c.Folder, &c.Path, &after, &at, &o, &n, &c.Revert); err != nil {
			return nil, err
		}
		c.After, c.At = time.UnixMilli(after), time.UnixMilli(at)
		for _, x := range []struct {
			s sql.NullString
			f **File
		}{{o, &c.Old}, {n, &c.New}} {
			if x.s.Valid {
				*x.f = &File{Path: c.Path}
				if err := json.Unmarshal([]byte(x.s.String), *x.f); err != nil {
					return nil, err
				}
			}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// PruneFiles 删除早于 before 的历史，返回仍然需要的内容。
func (s *Store) PruneFiles(before time.Time) (map[string]bool, error) {
	if _, err := s.db.Exec(`DELETE FROM file_changes WHERE at<?`, before.UnixMilli()); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT hash FROM files UNION SELECT json_extract(old,'$.hash') FROM file_changes WHERE old IS NOT NULL
		UNION SELECT json_extract(new,'$.hash') FROM file_changes WHERE new IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	used := map[string]bool{}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		used[h] = true
	}
	return used, rows.Err()
}
