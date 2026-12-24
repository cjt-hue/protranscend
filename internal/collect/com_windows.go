package collect

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/redact"
)

// withCOM 在固定线程上初始化 COM 并创建一个对象。
func withCOM(progID string, f func(*ole.IDispatch) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err != nil {
		// S_FALSE 表示本线程已初始化过，同样需要配对释放。
		var oe *ole.OleError
		if !errors.As(err, &oe) || oe.Code() != 1 {
			return fmt.Errorf("初始化 COM: %w", err)
		}
	}
	defer ole.CoUninitialize()
	unk, err := oleutil.CreateObject(progID)
	if err != nil {
		return fmt.Errorf("创建 %s: %w", progID, err)
	}
	defer unk.Release()
	d, err := unk.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return err
	}
	defer d.Release()
	return f(d)
}

func child(d *ole.IDispatch, method string, args ...any) (*ole.IDispatch, error) {
	v, err := oleutil.CallMethod(d, method, args...)
	if err != nil {
		return nil, err
	}
	return v.ToIDispatch(), nil
}

func prop(d *ole.IDispatch, name string) any {
	v, err := oleutil.GetProperty(d, name)
	if err != nil {
		return nil
	}
	defer v.Clear()
	return v.Value()
}

// items 遍历 COM 集合（下标从 1 开始）。
func comItems(col *ole.IDispatch, f func(*ole.IDispatch)) {
	n, _ := prop(col, "Count").(int32)
	for i := int32(1); i <= n; i++ {
		v, err := oleutil.GetProperty(col, "Item", i)
		if err != nil {
			continue
		}
		if d := v.ToIDispatch(); d != nil {
			f(d)
			d.Release()
		}
	}
}

func tasks(*Context) (model.Items, error) {
	out := model.Items{}
	err := withCOM("Schedule.Service", func(svc *ole.IDispatch) error {
		if _, err := oleutil.CallMethod(svc, "Connect"); err != nil {
			return fmt.Errorf("连接计划任务服务: %w", err)
		}
		folder, err := child(svc, "GetFolder", `\`)
		if err != nil {
			return err
		}
		defer folder.Release()
		return walkTasks(folder, out)
	})
	return out, err
}

func walkTasks(folder *ole.IDispatch, out model.Items) error {
	const includeHidden = 1
	list, err := child(folder, "GetTasks", includeHidden)
	if err != nil {
		return fmt.Errorf("列出计划任务: %w", err)
	}
	comItems(list, func(t *ole.IDispatch) {
		path, _ := prop(t, "Path").(string)
		text, _ := prop(t, "Xml").(string)
		if path == "" {
			return
		}
		a := map[string]string{"name": path}
		if on, ok := prop(t, "Enabled").(bool); ok && !on {
			a["disabled"] = "1"
		}
		a["command"], a["author"] = parseTask(text)
		out.Add(strings.ToLower(path), a)
	})
	list.Release()

	subs, err := child(folder, "GetFolders", 0)
	if err != nil {
		return fmt.Errorf("列出计划任务目录: %w", err)
	}
	defer subs.Release()
	var werr error
	comItems(subs, func(f *ole.IDispatch) {
		if werr == nil {
			werr = walkTasks(f, out)
		}
	})
	return werr
}

func parseTask(text string) (command, author string) {
	var t struct {
		Author string                                `xml:"RegistrationInfo>Author"`
		Execs  []struct{ Command, Arguments string } `xml:"Actions>Exec"`
		Com    []struct{ ClassId string }            `xml:"Actions>ComHandler"`
	}
	d := xml.NewDecoder(strings.NewReader(text))
	// 声明写的是 UTF-16，但经过 COM 传来的已经是普通字符串。
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	if d.Decode(&t) != nil {
		return "", ""
	}
	var parts []string
	for _, e := range t.Execs {
		parts = append(parts, imagePath(strings.TrimSpace(e.Command+" "+e.Arguments)))
	}
	for _, c := range t.Com {
		parts = append(parts, "COM "+c.ClassId)
	}
	if strings.HasPrefix(t.Author, "$(@") {
		t.Author = ""
	}
	return strings.Join(parts, " ; "), t.Author
}

func autostart(c *Context) (model.Items, error) {
	out := model.Items{}
	for _, r := range runRoots {
		for _, sub := range []string{"Run", "RunOnce"} {
			k, err := registry.OpenKey(r.hive, r.path+sub, registry.QUERY_VALUE)
			if errors.Is(err, registry.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("打开自启项: %w", err)
			}
			names, err := k.ReadValueNames(-1)
			if err != nil {
				k.Close()
				return nil, err
			}
			approved := "Run"
			if r.name == "hklm32" {
				approved = "Run32"
			}
			for _, n := range names {
				cmd, typ, err := k.GetStringValue(n)
				if err != nil {
					continue
				}
				a := map[string]string{"name": n, "command": imagePath(cmd), "regkey": r.name + `\` + sub, "raw": c.secretHash(cmd), "type": "REG_SZ"}
				if typ == registry.EXPAND_SZ {
					a["type"] = "REG_EXPAND_SZ"
				}
				if sub == "Run" && !startupApproved(r.hive, approved, n) {
					a["disabled"] = "1"
				}
				out.Add(strings.ToLower(r.name+`\`+sub+`\`+n), a)
			}
			k.Close()
		}
	}
	return out, startupFolders(out)
}

// startupApproved 读取任务管理器“启动应用”页的开关。首字节为奇数表示已禁用。
func startupApproved(hive registry.Key, sub, name string) bool {
	k, err := registry.OpenKey(hive, approvedKey+sub, registry.QUERY_VALUE)
	if err != nil {
		return true
	}
	defer k.Close()
	b, _, err := k.GetBinaryValue(name)
	return err != nil || len(b) == 0 || b[0]&1 == 0
}

func startupFolders(out model.Items) error {
	type link struct{ scope, path string }
	var links []link
	for _, f := range []struct {
		scope string
		id    *windows.KNOWNFOLDERID
		hive  registry.Key
	}{{"user", windows.FOLDERID_Startup, registry.CURRENT_USER}, {"common", windows.FOLDERID_CommonStartup, registry.LOCAL_MACHINE}} {
		dir, err := windows.KnownFolderPath(f.id, 0)
		if err != nil {
			continue
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			continue // 目录可能不存在
		}
		for _, e := range files {
			if e.IsDir() || strings.EqualFold(e.Name(), "desktop.ini") {
				continue
			}
			p := filepath.Join(dir, e.Name())
			links = append(links, link{f.scope, p})
			a := map[string]string{"name": e.Name(), "file": p, "command": p}
			if !startupApproved(f.hive, "StartupFolder", e.Name()) {
				a["disabled"] = "1"
			}
			out.Add(strings.ToLower(`startup-`+f.scope+`\`+e.Name()), a)
		}
	}
	if len(links) == 0 {
		return nil
	}
	// 快捷方式的目标读不出来时，保留快捷方式自身的路径。
	return withCOM("WScript.Shell", func(sh *ole.IDispatch) error {
		for _, l := range links {
			if !strings.EqualFold(filepath.Ext(l.path), ".lnk") {
				continue
			}
			s, err := child(sh, "CreateShortcut", l.path)
			if err != nil {
				continue
			}
			target, _ := prop(s, "TargetPath").(string)
			args, _ := prop(s, "Arguments").(string)
			s.Release()
			if target != "" {
				out[strings.ToLower(`startup-`+l.scope+`\`+filepath.Base(l.path))].Attrs["command"] = redact.Command(strings.TrimSpace(target + " " + args))
			}
		}
		return nil
	})
}
