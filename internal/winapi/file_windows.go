// Package winapi 封装标准库和 x/sys 没有直接提供的 Windows 接口。
package winapi

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Version 是程序文件里的版本资源。
type Version struct{ File, Company, Product string }

// FileVersion 读取版本资源；没有时返回错误。
func FileVersion(path string) (Version, error) {
	var v Version
	n, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil {
		return v, err
	}
	buf := make([]byte, n)
	if err := windows.GetFileVersionInfo(path, 0, n, unsafe.Pointer(&buf[0])); err != nil {
		return v, err
	}
	var fixed *windows.VS_FIXEDFILEINFO
	size := uint32(unsafe.Sizeof(*fixed))
	if err := windows.VerQueryValue(unsafe.Pointer(&buf[0]), `\`, unsafe.Pointer(&fixed), &size); err != nil {
		return v, err
	}
	v.File = fmt.Sprintf("%d.%d.%d.%d", fixed.FileVersionMS>>16, fixed.FileVersionMS&0xffff, fixed.FileVersionLS>>16, fixed.FileVersionLS&0xffff)

	var trans *[2]uint16
	if err := windows.VerQueryValue(unsafe.Pointer(&buf[0]), `\VarFileInfo\Translation`, unsafe.Pointer(&trans), &size); err != nil || size < 4 {
		return v, nil
	}
	get := func(name string) string {
		var p *uint16
		var n uint32
		q := fmt.Sprintf(`\StringFileInfo\%04x%04x\%s`, trans[0], trans[1], name)
		if windows.VerQueryValue(unsafe.Pointer(&buf[0]), q, unsafe.Pointer(&p), &n) != nil || n == 0 {
			return ""
		}
		return strings.TrimSpace(windows.UTF16ToString(unsafe.Slice(p, n)))
	}
	v.Company, v.Product = get("CompanyName"), get("ProductName")
	return v, nil
}

var (
	crypt32              = windows.NewLazySystemDLL("crypt32.dll")
	procCryptMsgGetParam = crypt32.NewProc("CryptMsgGetParam")
	procCryptMsgClose    = crypt32.NewProc("CryptMsgClose")
)

// Signer 验证文件自带的数字签名，返回签名者名称。没有签名或签名无效时返回空。
// 许多 Windows 自带文件的签名存放在系统目录（catalog）里，这里查不到，也返回空。
func Signer(path string) string {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	file := windows.WinTrustFileInfo{Size: uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})), FilePath: p16}
	data := windows.WinTrustData{
		Size: uint32(unsafe.Sizeof(windows.WinTrustData{})), UIChoice: windows.WTD_UI_NONE, RevocationChecks: windows.WTD_REVOKE_NONE,
		UnionChoice: windows.WTD_CHOICE_FILE, StateAction: windows.WTD_STATEACTION_VERIFY,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&file),
		ProvFlags:                       windows.WTD_CACHE_ONLY_URL_RETRIEVAL, // 不联网
	}
	verr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	data.StateAction = windows.WTD_STATEACTION_CLOSE
	windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	if verr != nil {
		return ""
	}

	var store, msg windows.Handle
	err = windows.CryptQueryObject(windows.CERT_QUERY_OBJECT_FILE, unsafe.Pointer(p16), windows.CERT_QUERY_CONTENT_FLAG_PKCS7_SIGNED_EMBED,
		windows.CERT_QUERY_FORMAT_FLAG_BINARY, 0, nil, nil, nil, &store, &msg, nil)
	if err != nil {
		return ""
	}
	defer windows.CertCloseStore(store, 0)
	defer procCryptMsgClose.Call(uintptr(msg))

	const cmsgSignerCertInfo = 7
	var n uint32
	if r, _, _ := procCryptMsgGetParam.Call(uintptr(msg), cmsgSignerCertInfo, 0, 0, uintptr(unsafe.Pointer(&n))); r == 0 || n == 0 {
		return ""
	}
	info := make([]uint64, (n+7)/8) // 按 8 字节对齐
	if r, _, _ := procCryptMsgGetParam.Call(uintptr(msg), cmsgSignerCertInfo, 0, uintptr(unsafe.Pointer(&info[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return ""
	}
	cert, err := windows.CertFindCertificateInStore(store, windows.X509_ASN_ENCODING|windows.PKCS_7_ASN_ENCODING, 0,
		windows.CERT_FIND_SUBJECT_CERT, unsafe.Pointer(&info[0]), nil)
	if err != nil {
		return ""
	}
	defer windows.CertFreeCertificateContext(cert)
	name := make([]uint16, 256)
	windows.CertGetNameString(cert, windows.CERT_NAME_SIMPLE_DISPLAY_TYPE, 0, nil, &name[0], uint32(len(name)))
	return windows.UTF16ToString(name)
}

var (
	shlwapi              = windows.NewLazySystemDLL("shlwapi.dll")
	procAssocQueryString = shlwapi.NewProc("AssocQueryStringW")
)

// 文件关联的查询内容。
const (
	AssocExecutable  = 2
	AssocFriendlyApp = 4
	AssocProgID      = 20
)

// AssocQuery 查询某个扩展名的默认打开方式，查不到时返回空。
func AssocQuery(ext string, what int) string {
	const ignoreUnknown = 0x400 // 没有关联时直接失败，而不是返回“打开方式”对话框
	e, err := windows.UTF16PtrFromString(ext)
	if err != nil {
		return ""
	}
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	r, _, _ := procAssocQueryString.Call(ignoreUnknown, uintptr(what), uintptr(unsafe.Pointer(e)), 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if r != 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

// Elevated 判断当前进程是否有管理员权限。
func Elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// HideWindow 让子进程不弹出控制台窗口。
func HideWindow() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
