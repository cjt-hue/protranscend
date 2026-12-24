// Package files 为用户指定的文件夹保存历史版本，让 AI 改过、删掉的文件可以恢复。
//
// 每次扫描只读取大小或修改时间变了的文件。内容按哈希存一份，相同的文件不重复占用空间。
package files

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/store"
)

const (
	MaxFile  = 50 << 20 // 超过这个大小的文件不备份
	MaxTotal = 2 << 30  // 一个文件夹需要备份的内容超过这么多时拒绝添加
	Keep     = 30 * 24 * time.Hour
)

// 可以重新生成、文件又特别多的文件夹不备份。
var skipDirs = map[string]bool{".git": true, "node_modules": true, ".venv": true, "venv": true, "__pycache__": true, ".gradle": true, ".next": true, ".cache": true, "$recycle.bin": true, "system volume information": true}

// Keeper 管理受保护的文件夹。
type Keeper struct {
	Store *store.Store
	Dir   string // 内容存放的位置
	Now   func() time.Time
}

func New(s *store.Store) *Keeper {
	return &Keeper{s, filepath.Join(filepath.Dir(s.Path()), "files"), time.Now}
}

// Skipped 说明哪些文件没有备份。
type Skipped struct {
	Path, Why string
}

// Add 开始保护一个文件夹，并保存它现在的内容。
func (k *Keeper) Add(dir string) (files int, size int64, skipped []Skipped, err error) {
	dir, err = filepath.Abs(dir)
	if err != nil {
		return
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return
	}
	if fi, e := os.Stat(dir); e != nil {
		return 0, 0, nil, e
	} else if !fi.IsDir() {
		return 0, 0, nil, errors.New("这不是文件夹")
	}
	if inside(k.Dir, dir) || inside(dir, k.Dir) {
		return 0, 0, nil, errors.New("不能保护 whodid 自己存放数据的位置")
	}
	folders, err := k.Store.Folders()
	if err != nil {
		return
	}
	for _, f := range folders {
		if inside(dir, f) || inside(f, dir) {
			return 0, 0, nil, fmt.Errorf("和已经保护的 %s 重叠", f)
		}
	}
	found, _, err := walk(dir)
	if err != nil {
		return
	}
	for _, f := range found {
		if f.Size <= MaxFile {
			size += f.Size
		}
	}
	if size > MaxTotal {
		return 0, size, nil, fmt.Errorf("需要备份的内容有 %.1f GB，超过上限 %d GB，请选择更小的文件夹", float64(size)/(1<<30), MaxTotal>>30)
	}
	if err = k.Store.AddFolder(dir); err != nil {
		return
	}
	if _, skipped, err = k.scan(dir, true); err != nil {
		k.Store.RemoveFolder(dir)
	}
	return len(found) - len(skipped), size, skipped, err
}

// inside 判断 p 是不是 dir 本身或在它里面。Windows 的路径不区分大小写。
func inside(p, dir string) bool {
	p, dir = strings.ToLower(filepath.Clean(p)), strings.ToLower(filepath.Clean(dir))
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// walk 列出文件夹里的文件。unread 是读不了的子文件夹，不能把里面的文件当成已删除。
func walk(dir string) (files map[string]store.File, unread []string, err error) {
	if _, err := os.ReadDir(dir); err != nil {
		return nil, nil, err // 整个文件夹读不到（例如移动硬盘拔掉了）时，不能当作全部删除
	}
	files = map[string]store.File{}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			unread = append(unread, p)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p != dir && skipDirs[strings.ToLower(d.Name())] {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() { // 链接、只存在云端的占位文件等
			return nil
		}
		info, err := d.Info()
		if err != nil {
			unread = append(unread, p)
			return nil
		}
		files[p] = store.File{Path: p, Size: info.Size(), Mtime: info.ModTime().UnixMicro()}
		return nil
	})
	return files, unread, err
}

// Scan 检查所有受保护的文件夹，返回新发现的变化数量。
func (k *Keeper) Scan() (int, error) {
	folders, err := k.Store.Folders()
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, f := range folders {
		c, _, err := k.scan(f, false)
		n += c
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f, err))
		}
	}
	return n, errors.Join(errs...)
}

func (k *Keeper) scan(dir string, first bool) (int, []Skipped, error) {
	old, prev, err := k.Store.Files(dir)
	if err != nil {
		return 0, nil, err
	}
	started := k.Now()
	now, unread, err := walk(dir)
	if err != nil {
		return 0, nil, err
	}
	var changes []store.FileChange
	var state []store.File // 只有修改时间变了、内容没变的文件
	var skipped []Skipped
	for p, f := range now {
		o, had := old[p]
		if had && o.Size == f.Size && o.Mtime == f.Mtime {
			continue
		}
		if f.Size > MaxFile {
			skipped = append(skipped, Skipped{p, fmt.Sprintf("%d MB，太大", f.Size>>20)})
			f.Hash = "" // 仍然记下它变过，只是不能恢复
		} else if f.Hash, err = k.save(p); err != nil {
			if errors.Is(err, errSpace) {
				return 0, skipped, err
			}
			skipped = append(skipped, Skipped{p, err.Error()}) // 正被占用，下次扫描再试
			continue
		}
		if had && f.Hash != "" && o.Hash == f.Hash {
			state = append(state, f)
			continue
		}
		c := store.FileChange{Folder: dir, Path: p, After: prev, At: started, New: &f}
		if had {
			c.Old = &o
		}
		changes = append(changes, c)
	}
next:
	for p, o := range old {
		if _, ok := now[p]; ok {
			continue
		}
		for _, u := range unread {
			if inside(p, u) {
				continue next
			}
		}
		changes = append(changes, store.FileChange{Folder: dir, Path: p, After: prev, At: started, Old: &o})
	}
	n, err := k.Store.SaveFiles(dir, started, changes, state, !first)
	return n, skipped, err
}

var errSpace = errors.New("磁盘剩余空间不足，已停止备份")

func (k *Keeper) blob(hash string) string { return filepath.Join(k.Dir, hash[:2], hash+".gz") }

// save 把一个文件的内容存起来，返回哈希。
func (k *Keeper) save(path string) (string, error) {
	in, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	if err := os.MkdirAll(k.Dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(k.Dir, "tmp-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	z, _ := gzip.NewWriterLevel(tmp, gzip.BestSpeed)
	n, err := io.Copy(io.MultiWriter(z, h), io.LimitReader(in, MaxFile+1))
	if err == nil && n > MaxFile {
		err = errors.New("读取时变得太大")
	}
	if err == nil {
		err = z.Close()
	}
	if err == nil {
		err = tmp.Close()
	}
	if err != nil {
		if full(err) {
			return "", errSpace
		}
		return "", err
	}
	hash := hex.EncodeToString(h.Sum(nil))
	dst := k.blob(hash)
	if _, err := os.Stat(dst); err == nil {
		return hash, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	return hash, os.Rename(tmp.Name(), dst)
}

// Hash 返回一个文件现在的内容哈希；文件不存在时为空。
func Hash(path string) (string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Text 取出保存过的内容，最多 limit 字节。
func (k *Keeper) Text(hash string, limit int64) ([]byte, error) {
	f, err := os.Open(k.blob(hash))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(z, limit))
}

// Step 是恢复一个文件的计划：从 Now 回到 Before。
type Step struct {
	Path        string
	Before, Now *store.File // nil 表示不存在
	Err         error       // 不能恢复的原因
}

// Plan 把若干条变化合并成每个文件一步，并检查现在能不能恢复。changes 按时间排列。
// later 返回一个文件在某条变化之后有没有别的变化。
func Plan(changes []store.FileChange, later func(c store.FileChange) bool) []Step {
	index := map[string]int{}
	var steps []Step
	last := map[string]store.FileChange{}
	for _, c := range changes {
		i, ok := index[c.Path]
		if !ok {
			i = len(steps)
			index[c.Path] = i
			steps = append(steps, Step{Path: c.Path, Before: c.Old})
		} else if !same(last[c.Path].New, c.Old) {
			steps[i].Err = errors.New("这次会话期间还有别的程序改过它")
		}
		steps[i].Now = c.New
		last[c.Path] = c
	}
	out := steps[:0]
	for _, s := range steps {
		if same(s.Before, s.Now) {
			continue // 改过又改回来了，或新建后又删掉了
		}
		switch {
		case s.Err != nil:
		case later(last[s.Path]):
			s.Err = errors.New("之后又被改过，不能直接覆盖")
		case s.Before != nil && s.Before.Hash == "":
			s.Err = errors.New("原来的文件太大，没有备份")
		default:
			h, err := Hash(s.Path)
			if err != nil {
				s.Err = err
			} else if s.Now == nil && h != "" || s.Now != nil && s.Now.Hash != h {
				s.Err = errors.New("现在的内容和记录的不一致，可能刚被改过")
			}
		}
		out = append(out, s)
	}
	return out
}

func same(a, b *store.File) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Hash == b.Hash && a.Hash != ""
}

// Apply 恢复一个文件。现在的内容已经保存过，所以恢复本身也能再撤销。
func (k *Keeper) Apply(s Step) error {
	if s.Now != nil {
		if _, err := os.Stat(k.blob(s.Now.Hash)); err != nil {
			return errors.New("现在的内容没有备份，不能覆盖")
		}
	}
	if s.Before == nil {
		return os.Remove(s.Path)
	}
	in, err := os.Open(k.blob(s.Before.Hash))
	if err != nil {
		return fmt.Errorf("旧内容不存在: %w", err)
	}
	defer in.Close()
	z, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil {
		return err
	}
	// 先写到旁边的临时文件并核对，再替换，中途断电也不会留下半个文件。
	tmp, err := os.CreateTemp(filepath.Dir(s.Path), ".whodid-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), z)
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != s.Before.Hash {
		return errors.New("备份已损坏")
	}
	t := time.UnixMicro(s.Before.Mtime)
	if err := os.Chtimes(tmp.Name(), t, t); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.Path)
}

// Clean 删除过期的历史和不再需要的内容。
func (k *Keeper) Clean() error {
	used, err := k.Store.PruneFiles(k.Now().Add(-Keep))
	if err != nil {
		return err
	}
	err = filepath.WalkDir(k.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil || k.Now().Sub(info.ModTime()) < time.Hour { // 可能正有另一个进程刚写完、还没登记
			return nil
		}
		if !used[strings.TrimSuffix(d.Name(), ".gz")] {
			return os.Remove(p)
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Size 返回备份占用的空间。
func (k *Keeper) Size() (n int64) {
	filepath.WalkDir(k.Dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}
