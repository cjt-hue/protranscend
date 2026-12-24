package files

import (
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/agent"
	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/store"
)

// Entry 是一条文件变化，以及是不是 AI 造成的判断。
type Entry struct {
	Change  store.FileChange `json:"change"`
	Level   attribute.Level  `json:"level"`
	Text    string           `json:"text"`
	Command string           `json:"command,omitempty"`
}

// Session 是一次 AI 会话改过的文件。ID 为空的一组不属于任何会话。
type Session struct {
	ID      string    `json:"id"`
	Agent   string    `json:"agent"`
	Project string    `json:"project,omitempty"`
	First   time.Time `json:"first"`
	Last    time.Time `json:"last"`
	Entries []Entry   `json:"entries"`
}

// Short 是显示和输入时用的短编号。
func (s *Session) Short() string { return s.ID[:min(8, len(s.ID))] }

// Sure 返回能算在这次会话头上的变化。
func (s *Session) Sure() []store.FileChange {
	var out []store.FileChange
	for _, e := range s.Entries {
		if e.Level != attribute.Unknown {
			out = append(out, e.Change)
		}
	}
	return out
}

func norm(p string) string {
	return strings.ToLower(filepath.Clean(strings.ReplaceAll(p, "/", string(filepath.Separator))))
}

// canonical 把路径换成文件系统里的标准写法；文件已经删除时，从仍然存在的上级目录开始换。
func canonical(p string, known map[string]string) string {
	if p == "" || !filepath.IsAbs(p) {
		return p
	}
	if v, ok := known[p]; ok {
		return v
	}
	out := p
	if v, err := filepath.EvalSymlinks(p); err == nil {
		out = v
	} else if d := filepath.Dir(p); d != p {
		out = filepath.Join(canonical(d, known), filepath.Base(p))
	}
	known[p] = out
	return out
}

// Group 把文件变化归到各次 AI 会话，最近的在前；other 是看不出和 AI 有关的变化。
func Group(changes []store.FileChange, cmds []agent.Command) (list []*Session, other []Entry) {
	byID := map[string]*Session{}
	cmds = append([]agent.Command(nil), cmds...)
	known := map[string]string{}
	for i := range cmds { // 会话记录里可能是 RUNNER~1 这样的短写法，或经过链接的路径
		cmds[i].File, cmds[i].Project = canonical(cmds[i].File, known), canonical(cmds[i].Project, known)
	}
	for _, c := range changes {
		if c.Revert {
			continue
		}
		var best *agent.Command
		e := Entry{Change: c, Level: attribute.Unknown}
		rank := 0
		for i := range cmds {
			m := &cmds[i]
			// 会话记录和文件时间有一点误差；改文件的命令一定早于发现变化的那次扫描。
			if m.Start.After(c.At) || m.End.Add(2*time.Second).Before(c.After) {
				continue
			}
			exact := c.New == nil || c.When().Equal(c.At) || !c.When().Before(m.Start.Add(-time.Second)) && !c.When().After(m.End.Add(2*time.Second))
			r, level, text := 0, attribute.Unknown, ""
			switch {
			case m.File != "" && norm(m.File) == norm(c.Path):
				r, level, text = 3, attribute.High, "它的会话记录里直接修改了这个文件"
			case m.File != "" || !exact:
				continue
			case names(m.Text, filepath.Base(c.Path)):
				r, level, text = 2, attribute.Medium, "当时它执行的命令提到了这个文件"
			case m.Project != "" && inside(c.Path, m.Project):
				r, text = 1, "文件在它工作的文件夹里，当时它正在执行命令，但不能确定"
			}
			if r > 0 && r >= rank { // 同样可信时取最近的一条
				best, rank = m, r
				e.Level, e.Text, e.Command = level, text, ""
				if m.File == "" {
					e.Command = m.Text
				}
			}
		}
		if best == nil {
			other = append(other, e)
			continue
		}
		s := byID[best.Session]
		if s == nil {
			s = &Session{ID: best.Session, Agent: best.Agent, First: c.When()}
			byID[best.Session] = s
			list = append(list, s)
		}
		s.Project, s.Last = best.Project, c.When()
		s.Entries = append(s.Entries, e)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Last.After(list[j].Last) })
	return list, other
}

// names 判断命令里有没有完整地写出这个文件名。
func names(text, file string) bool {
	text, file = strings.ToLower(text), strings.ToLower(file)
	part := func(b byte) bool {
		return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' || b == '-' || b == '.' || b >= 0x80
	}
	for from := 0; ; {
		i := strings.Index(text[from:], file)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(file)
		if (i == 0 || !part(text[i-1])) && (end == len(text) || !part(text[end])) {
			return true
		}
		from = i + 1
	}
}
