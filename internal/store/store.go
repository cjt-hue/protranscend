// Package store 把变化保存在本机的 SQLite 数据库里。
//
// 变化只追加不修改；隔一段时间另存一份完整状态，这样还原某一时刻时，
// 只需从最近的完整状态开始，重放之后的少量变化。
package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // 纯 Go 实现，不需要 C 编译器

	"github.com/cjt-hue/protranscend/internal/model"
)

// 累计这么多条变化后，另存一份完整状态。
const fullEvery = 300

const schema = `
CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS snapshots(
	id INTEGER PRIMARY KEY, at INTEGER NOT NULL, reason TEXT NOT NULL, state BLOB);
CREATE TABLE IF NOT EXISTS changes(
	id INTEGER PRIMARY KEY, snap INTEGER NOT NULL REFERENCES snapshots(id),
	after INTEGER NOT NULL, at INTEGER NOT NULL, category TEXT NOT NULL, key TEXT NOT NULL,
	kind TEXT NOT NULL, old TEXT, new TEXT, extra TEXT);
CREATE INDEX IF NOT EXISTS changes_at ON changes(at);
CREATE INDEX IF NOT EXISTS changes_snap ON changes(snap);
CREATE TABLE IF NOT EXISTS attributions(
	change_id INTEGER PRIMARY KEY REFERENCES changes(id), exact INTEGER NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS evidence(
	change_id INTEGER NOT NULL REFERENCES changes(id), source TEXT NOT NULL, kind TEXT NOT NULL,
	score INTEGER NOT NULL, text TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS evidence_change ON evidence(change_id);
CREATE TABLE IF NOT EXISTS processes(
	guid TEXT PRIMARY KEY, parent TEXT NOT NULL, started INTEGER NOT NULL, body TEXT NOT NULL) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS processes_started ON processes(started);
CREATE TABLE IF NOT EXISTS writes(
	record INTEGER NOT NULL, at INTEGER NOT NULL, body TEXT NOT NULL,
	PRIMARY KEY(record, at)) WITHOUT ROWID; -- 日志清空后编号会重来，所以要加上时间
CREATE INDEX IF NOT EXISTS writes_at ON writes(at);
CREATE TABLE IF NOT EXISTS vault(hash TEXT PRIMARY KEY, body BLOB NOT NULL, seen INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS marks(id INTEGER PRIMARY KEY, name TEXT NOT NULL, at INTEGER NOT NULL);
`

// Store 是打开的数据库。
type Store struct {
	db   *sql.DB
	path string
	// Recovered 不为空时，说明这次打开时发现数据库损坏并做了处理。
	Recovered string
}

func openDB(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// 每个写事务一开始就取得写锁，后台记录和手动命令同时运行时会排队而不是报错。
	db, err := sql.Open("sqlite", path+"?_txlock=immediate&_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema + fileSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("打开数据库 %s: %w", path, err)
	}
	return &Store{db: db, path: path}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Path 返回数据库文件位置。
func (s *Store) Path() string { return s.path }

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
	Exec(string, ...any) (sql.Result, error)
}

func getMeta(q querier, k string) (string, error) {
	var v string
	err := q.QueryRow(`SELECT v FROM meta WHERE k=?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func setMeta(q querier, k, v string) error {
	_, err := q.Exec(`INSERT INTO meta(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
	return err
}

func (s *Store) Meta(k string) (string, error) { return getMeta(s.db, k) }
func (s *Store) SetMeta(k, v string) error     { return setMeta(s.db, k, v) }

// Secret 返回本机随机密钥，首次使用时生成。
func (s *Store) Secret() ([]byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(`INSERT INTO meta(k,v) VALUES('secret',?) ON CONFLICT(k) DO NOTHING`, hex.EncodeToString(b)); err != nil {
		return nil, err
	}
	v, err := s.Meta("secret")
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(v)
}

func encodeState(st model.State) ([]byte, error) {
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if err := json.NewEncoder(z).Encode(st); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeState(b []byte) (model.State, error) {
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	var st model.State
	return st, json.NewDecoder(z).Decode(&st)
}

// ErrNoData 表示那个时刻还没有任何记录。
var ErrNoData = errors.New("那个时间还没有记录")

// StateAt 还原某一时刻已记录的状态。
func (s *Store) StateAt(t time.Time) (model.State, error) { return stateAt(s.db, t) }

func stateAt(q querier, t time.Time) (model.State, error) {
	var id int64
	var blob []byte
	err := q.QueryRow(`SELECT id,state FROM snapshots WHERE state IS NOT NULL AND at<=? ORDER BY id DESC LIMIT 1`, t.UnixMilli()).Scan(&id, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoData
	}
	if err != nil {
		return nil, err
	}
	st, err := decodeState(blob)
	if err != nil {
		return nil, fmt.Errorf("读取完整状态 #%d: %w", id, err)
	}
	cs, err := queryChanges(q, `snap>? AND at<=?`, id, t.UnixMilli())
	if err != nil {
		return nil, err
	}
	for _, c := range cs {
		st.Apply(c)
	}
	return st, nil
}

// Collected 是一次采集的结果。没有成功采集的类别不出现在 State 里，不会被误认为“全部消失”。
type Collected struct {
	Started time.Time
	Done    time.Time
	Reason  string
	State   model.State
}

// ErrStale 表示采集期间已有更新的结果写入，本次结果作废。
var ErrStale = errors.New("已有更新的记录")

// Commit 对比并保存一次采集结果，返回新变化。enrich 在写入前补充信息（签名、附带标记），可为 nil。
func (s *Store) Commit(c Collected, enrich func(before, after model.State, changes []*model.Change)) ([]*model.Change, error) {
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var last sql.NullInt64
	if err := tx.QueryRow(`SELECT max(at) FROM snapshots`).Scan(&last); err != nil {
		return nil, err
	}
	at := c.Done
	if last.Valid {
		if last.Int64 > c.Started.UnixMilli() {
			return nil, ErrStale
		}
		if at.UnixMilli() <= last.Int64 { // 同一毫秒内的两次快照也要有先后
			at = time.UnixMilli(last.Int64 + 1)
		}
	}

	before, err := stateAt(tx, at)
	if errors.Is(err, ErrNoData) {
		before = model.State{}
	} else if err != nil {
		return nil, err
	}
	after := before.Clone()
	var changes []*model.Change
	newBaseline := false
	for _, cat := range model.AllCategories {
		items, ok := c.State[cat]
		if !ok {
			continue
		}
		seen, err := getMeta(tx, "seen:"+string(cat))
		if err != nil {
			return nil, err
		}
		after[cat] = items
		if seen == "" {
			newBaseline = true
		} else {
			prev, err := time.Parse(time.RFC3339Nano, seen)
			if err != nil {
				return nil, err
			}
			for _, ch := range model.Diff(cat, before[cat], items) {
				ch.After, ch.At = prev, at
				changes = append(changes, ch)
			}
		}
		if err := setMeta(tx, "seen:"+string(cat), c.Started.UTC().Format(time.RFC3339Nano)); err != nil {
			return nil, err
		}
	}
	if len(changes) == 0 && !newBaseline {
		return nil, tx.Commit()
	}
	if enrich != nil {
		enrich(before, after, changes)
	}

	var pending int
	if err := tx.QueryRow(`SELECT count(*) FROM changes WHERE snap>coalesce((SELECT max(id) FROM snapshots WHERE state IS NOT NULL),0)`).Scan(&pending); err != nil {
		return nil, err
	}
	var blob []byte
	if newBaseline || pending+len(changes) >= fullEvery {
		if blob, err = encodeState(after); err != nil {
			return nil, err
		}
	}
	res, err := tx.Exec(`INSERT INTO snapshots(at,reason,state) VALUES(?,?,?)`, at.UnixMilli(), c.Reason, blob)
	if err != nil {
		return nil, err
	}
	snap, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	ins, err := tx.Prepare(`INSERT INTO changes(snap,after,at,category,key,kind,old,new,extra) VALUES(?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, err
	}
	defer ins.Close()
	for _, ch := range changes {
		ch.SnapID = snap
		oldJ, newJ, extra := toJSON(ch.Old), toJSON(ch.New), sql.NullString{}
		if len(ch.Extra) > 0 {
			b, _ := json.Marshal(ch.Extra)
			extra = sql.NullString{String: string(b), Valid: true}
		}
		res, err := ins.Exec(snap, ch.After.UnixMilli(), ch.At.UnixMilli(), string(ch.Category), ch.Key, string(ch.Kind), oldJ, newJ, extra)
		if err != nil {
			return nil, err
		}
		if ch.ID, err = res.LastInsertId(); err != nil {
			return nil, err
		}
	}
	return changes, tx.Commit()
}

func toJSON(it *model.Item) sql.NullString {
	if it == nil {
		return sql.NullString{}
	}
	b, _ := json.Marshal(it) // 只含字符串，不会失败
	return sql.NullString{String: string(b), Valid: true}
}

func queryChanges(q querier, where string, args ...any) ([]*model.Change, error) {
	rows, err := q.Query(`SELECT c.id,c.snap,c.after,c.at,coalesce(a.exact,0),c.category,c.key,c.kind,c.old,c.new,c.extra
		FROM changes c LEFT JOIN attributions a ON a.change_id=c.id WHERE `+where+` ORDER BY c.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Change
	for rows.Next() {
		var c model.Change
		var after, at, exact int64
		var o, n, x sql.NullString
		if err := rows.Scan(&c.ID, &c.SnapID, &after, &at, &exact, &c.Category, &c.Key, &c.Kind, &o, &n, &x); err != nil {
			return nil, err
		}
		c.After, c.At = time.UnixMilli(after), time.UnixMilli(at)
		if exact != 0 {
			c.Exact = time.UnixMilli(exact)
		}
		for _, p := range []struct {
			src sql.NullString
			dst any
		}{{o, &c.Old}, {n, &c.New}, {x, &c.Extra}} {
			if p.src.Valid {
				if err := json.Unmarshal([]byte(p.src.String), p.dst); err != nil {
					return nil, fmt.Errorf("变化 #%d: %w", c.ID, err)
				}
			}
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

// Changes 返回某一时刻之后的全部变化，按发生顺序排列。
func (s *Store) Changes(since time.Time) ([]*model.Change, error) {
	return queryChanges(s.db, `c.at>?`, since.UnixMilli())
}

// Attribution 是判断结果的存储形式；Body 由 attribute 包定义。
type Attribution struct {
	ChangeID int64
	Exact    time.Time
	Body     any
	Evidence []Evidence
}

// Evidence 是一条证据。
type Evidence struct {
	Source, Kind, Text string
	Score              int
}

// SaveAttributions 覆盖保存若干条变化的来源判断。
func (s *Store) SaveAttributions(list []Attribution) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, a := range list {
		b, err := json.Marshal(a.Body)
		if err != nil {
			return err
		}
		var exact int64
		if !a.Exact.IsZero() {
			exact = a.Exact.UnixMilli()
		}
		if _, err := tx.Exec(`INSERT INTO attributions(change_id,exact,body) VALUES(?,?,?)
			ON CONFLICT(change_id) DO UPDATE SET exact=excluded.exact, body=excluded.body`, a.ChangeID, exact, string(b)); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM evidence WHERE change_id=?`, a.ChangeID); err != nil {
			return err
		}
		for _, e := range a.Evidence {
			if _, err := tx.Exec(`INSERT INTO evidence(change_id,source,kind,score,text) VALUES(?,?,?,?,?)`,
				a.ChangeID, e.Source, e.Kind, e.Score, e.Text); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// AttributionBodies 读取若干变化的判断结果。
func (s *Store) AttributionBodies(since time.Time) (map[int64]json.RawMessage, error) {
	rows, err := s.db.Query(`SELECT a.change_id,a.body FROM attributions a JOIN changes c ON c.id=a.change_id WHERE c.at>?`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]json.RawMessage{}
	for rows.Next() {
		var id int64
		var b string
		if err := rows.Scan(&id, &b); err != nil {
			return nil, err
		}
		out[id] = json.RawMessage(b)
	}
	return out, rows.Err()
}

// Mark 是用户记下的“正常时刻”。
type Mark struct {
	Name string
	At   time.Time
}

func (s *Store) AddMark(name string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO marks(name,at) VALUES(?,?)`, name, at.UnixMilli())
	return err
}

// Marks 返回全部标记，最近的在前。
func (s *Store) Marks() ([]Mark, error) {
	rows, err := s.db.Query(`SELECT name,at FROM marks ORDER BY at DESC,id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mark
	for rows.Next() {
		var m Mark
		var at int64
		if err := rows.Scan(&m.Name, &at); err != nil {
			return nil, err
		}
		m.At = time.UnixMilli(at)
		out = append(out, m)
	}
	return out, rows.Err()
}

// Stats 是 status 命令展示的概况。
type Stats struct {
	First, Last                                 time.Time
	Snapshots, Changes, Processes, Writes, Size int64
}

func (s *Store) Stats() (Stats, error) {
	var st Stats
	var first, last sql.NullInt64
	err := s.db.QueryRow(`SELECT min(at),max(at),count(*),(SELECT count(*) FROM changes),
		(SELECT count(*) FROM processes),(SELECT count(*) FROM writes) FROM snapshots`).
		Scan(&first, &last, &st.Snapshots, &st.Changes, &st.Processes, &st.Writes)
	if first.Valid {
		st.First, st.Last = time.UnixMilli(first.Int64), time.UnixMilli(last.Int64)
	}
	for _, suffix := range []string{"", "-wal"} {
		if fi, e := os.Stat(s.path + suffix); e == nil {
			st.Size += fi.Size()
		}
	}
	return st, err
}

// LastSeen 返回某一类别最近一次成功采集的时间，从未采集则为零值。
func (s *Store) LastSeen(cat model.Category) (time.Time, error) {
	v, err := s.Meta("seen:" + string(cat))
	if err != nil || v == "" {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, v)
}

// SaveEvents 保存一批系统日志事件，并记住读到哪里。重复的事件会被忽略。
func (s *Store) SaveEvents(procs []Process, writes []Write, bookmark string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range procs {
		b, _ := json.Marshal(p)
		if _, err := tx.Exec(`INSERT INTO processes(guid,parent,started,body) VALUES(?,?,?,?) ON CONFLICT(guid) DO NOTHING`,
			p.GUID, p.Parent, p.Started.UnixMilli(), string(b)); err != nil {
			return err
		}
	}
	for _, w := range writes {
		b, _ := json.Marshal(w)
		if _, err := tx.Exec(`INSERT INTO writes(record,at,body) VALUES(?,?,?) ON CONFLICT DO NOTHING`,
			int64(w.Record), w.At.UnixMilli(), string(b)); err != nil {
			return err
		}
	}
	if err := setMeta(tx, "sysmon:bookmark", bookmark); err != nil {
		return err
	}
	return tx.Commit()
}

// Process 是系统日志里的一次进程启动。
type Process struct {
	GUID        string    `json:"guid"`
	Parent      string    `json:"parent"`
	PID         int       `json:"pid"`
	Image       string    `json:"image"`
	Command     string    `json:"cmd"` // 已脱敏
	Company     string    `json:"company,omitempty"`
	ParentImage string    `json:"parentImage,omitempty"`
	Started     time.Time `json:"started"`
}

// Write 是系统日志里的一次注册表写入或文件创建。
type Write struct {
	Record uint64    `json:"record"`
	At     time.Time `json:"at"`
	GUID   string    `json:"guid"`
	Image  string    `json:"image"`
	Target string    `json:"target"` // 小写
	File   bool      `json:"file,omitempty"`
}

// Processes 返回某一时刻之后启动的进程。
func (s *Store) Processes(since time.Time) ([]Process, error) {
	return loadBodies[Process](s.db, `SELECT body FROM processes WHERE started>=? ORDER BY started`, since)
}

// Writes 返回某一时刻之后的写入。
func (s *Store) Writes(since time.Time) ([]Write, error) {
	return loadBodies[Write](s.db, `SELECT body FROM writes WHERE at>=? ORDER BY at,record`, since)
}

func loadBodies[T any](q querier, query string, since time.Time) ([]T, error) {
	rows, err := q.Query(query, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var b string
		var v T
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(b), &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// PruneEvents 删除过期的日志事件。来源判断已经写成文字证据，不受影响。
func (s *Store) PruneEvents(before time.Time) error {
	for _, q := range []string{`DELETE FROM processes WHERE started<?`, `DELETE FROM writes WHERE at<?`} {
		if _, err := s.db.Exec(q, before.UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}

// ResetPrivileged 让与权限有关的类别在下次记录时重新建立基线，用于切换记录身份之后。
func (s *Store) ResetPrivileged() error {
	rows, err := s.db.Query(`SELECT k FROM meta WHERE k LIKE 'elevated:%'`)
	if err != nil {
		return err
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, k)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, k := range keys {
		cat := k[len("elevated:"):]
		if _, err := s.db.Exec(`DELETE FROM meta WHERE k IN (?,?)`, k, "seen:"+cat); err != nil {
			return err
		}
	}
	return nil
}

// Vaulted 返回已经加密保存过的原值的指纹。
func (s *Store) Vaulted() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT hash FROM vault`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out[h] = true
	}
	return out, rows.Err()
}

// SaveVault 保存加密后的原值，并更新仍在使用的那些的时间；超过期限没有再出现的会被删除。
func (s *Store) SaveVault(fresh map[string][]byte, using []string, now, expired time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for h, b := range fresh {
		if _, err := tx.Exec(`INSERT INTO vault(hash,body,seen) VALUES(?,?,?) ON CONFLICT(hash) DO UPDATE SET body=excluded.body, seen=excluded.seen`, h, b, now.UnixMilli()); err != nil {
			return err
		}
	}
	for _, h := range using {
		if _, err := tx.Exec(`UPDATE vault SET seen=? WHERE hash=?`, now.UnixMilli(), h); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM vault WHERE seen<?`, expired.UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

// Vault 取出加密后的原值，没有时返回 nil。
func (s *Store) Vault(hash string) ([]byte, error) {
	var b []byte
	err := s.db.QueryRow(`SELECT body FROM vault WHERE hash=?`, hash).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return b, err
}
