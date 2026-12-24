// Package redact 负责脱敏：环境变量默认只存指纹，命令行和网址去掉可能的密钥。
package redact

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"
)

// 只有这些变量保存原文。它们都是路径或工具链设置，正常情况下不含密钥。
var plainEnv = map[string]bool{
	"PATH": true, "PATHEXT": true, "TEMP": true, "TMP": true, "COMSPEC": true, "OS": true,
	"JAVA_HOME": true, "JDK_HOME": true, "JRE_HOME": true, "CLASSPATH": true,
	"M2_HOME": true, "MAVEN_HOME": true, "GRADLE_HOME": true, "GRADLE_USER_HOME": true,
	"PYTHONHOME": true, "PYTHONPATH": true, "CONDA_PREFIX": true, "VIRTUAL_ENV": true,
	"GOROOT": true, "GOPATH": true, "GOBIN": true, "GO111MODULE": true,
	"NODE_PATH": true, "NVM_HOME": true, "NVM_SYMLINK": true, "PNPM_HOME": true, "BUN_INSTALL": true,
	"CARGO_HOME": true, "RUSTUP_HOME": true, "DOTNET_ROOT": true, "PSMODULEPATH": true,
	"ANDROID_HOME": true, "ANDROID_SDK_ROOT": true, "CUDA_PATH": true, "CUDA_HOME": true,
	"MINGW_HOME": true, "MSYS2_PATH_TYPE": true, "VCPKG_ROOT": true, "CMAKE_PREFIX_PATH": true,
	"INCLUDE": true, "LIB": true, "LD_LIBRARY_PATH": true,
}

// PlainEnv 判断一个环境变量能否保存原文。
func PlainEnv(name string) bool { return plainEnv[strings.ToUpper(name)] }

// Fingerprint 用本机密钥计算指纹：能比较是否相同，但拿到数据库也不能靠猜测批量还原。
func Fingerprint(key []byte, value string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(value))
	return hex.EncodeToString(m.Sum(nil))[:16]
}

const secretWord = `(?:pass(?:word|wd|phrase)?|pwd|secret|token|api[-_]?key|access[-_]?key|private[-_]?key|auth(?:orization)?|credential|bearer)`

var (
	// --api-key=xxx、/password:xxx、TOKEN=xxx；词可以是更长参数名的一部分，如 --my-token-file。
	reAssign = regexp.MustCompile(`(?i)([\w-]*` + secretWord + `[\w-]*\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s"';&]+)`)
	// --token xxx
	reFlag = regexp.MustCompile(`(?i)((?:^|\s)(?:--?|/)[\w-]*` + secretWord + `[\w-]*\s+)("[^"]*"|'[^']*'|[^\s"'-][^\s"']*)`)
	// Bearer xxx
	reBearer = regexp.MustCompile(`(?i)(\bbearer\s+)([^\s"']+)`)
	// https://user:pass@host
	reUserInfo = regexp.MustCompile(`(://)[^/\s"'@]+@`)
	reURLQuery = regexp.MustCompile(`(?i)(https?://[^\s"'?#]+)[?#][^\s"']*`)
	// 常见平台的密钥前缀
	reKnown = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|xox[abprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{30,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]+)`)
)

// setx NAME VALUE：值就是环境变量的内容，按同样的白名单处理。
var reSetx = regexp.MustCompile(`(?i)(\bsetx(?:\.exe)?"?\s+(?:/m\s+)?"?([^\s"/]+)"?\s+)("[^"]*"|[^\s"/]+)`)

var (
	// [Environment]::SetEnvironmentVariable('NAME', 'VALUE', 'User')
	reSetEnv = regexp.MustCompile(`(?i)(SetEnvironmentVariable\(\s*["']?([^"',\s]+)["']?\s*,\s*)("[^"]*"|'[^']*'|[^,)]+)`)
	// $env:NAME = "VALUE"、export NAME=VALUE
	reEnvAssign = regexp.MustCompile(`(?i)((?:\$env:|\bexport\s+)(\w+)\s*=\s*)("[^"]*"|'[^']*'|[^\s;&|]+)`)
	// Set-ItemProperty HKCU:\Environment -Name NAME -Value VALUE
	reRegEnv    = regexp.MustCompile(`(?i)ItemProperty\b.*\bEnvironment\b|\breg(?:\.exe)?"?\s+add\b.*\bEnvironment\b`)
	reRegName   = regexp.MustCompile(`(?i)(?:-Name|/v)\s+["']?(\w+)`)
	reRegValue  = regexp.MustCompile(`(?i)((?:-Value|/d)\s+)("[^"]*"|'[^']*'|[^\s;&|]+)`)
	reJSONValue = regexp.MustCompile(`(?i)("[^"]*` + secretWord + `[^"]*"\s*:\s*)("(?:[^"\\]|\\.)*"|[^\s,}]+)`)
	reXMLValue  = regexp.MustCompile(`(?i)(<([\w.:-]*` + secretWord + `[\w.:-]*)>)[^<]*(</)`)
)

// maskUnlessPlain 把匹配到的变量值换成 ***，白名单里的变量除外。
func maskUnlessPlain(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		g := re.FindStringSubmatch(m)
		if PlainEnv(g[2]) {
			return m
		}
		return g[1] + "***"
	})
}

// Script 用于 AI 执行的整段命令：除了命令行的规则，还处理各种设置环境变量的写法。
func Script(s string) string {
	s = maskUnlessPlain(reSetEnv, s)
	s = maskUnlessPlain(reEnvAssign, s)
	if reRegEnv.MatchString(s) {
		if m := reRegName.FindStringSubmatch(s); m == nil || !PlainEnv(m[1]) {
			s = reRegValue.ReplaceAllString(s, `${1}***`)
		}
	}
	s = reXMLValue.ReplaceAllString(reJSONValue.ReplaceAllString(s, `${1}"***"`), `${1}***${3}`)
	return Command(s)
}

// Text 去掉配置文件里疑似密钥的值。
func Text(s string) string {
	s = reJSONValue.ReplaceAllString(s, `${1}"***"`)
	s = reXMLValue.ReplaceAllString(s, `${1}***${3}`)
	s = reUserInfo.ReplaceAllString(s, `${1}***@`)
	s = reBearer.ReplaceAllString(s, `${1}***`)
	s = reLine.ReplaceAllString(s, `${1}***`)
	return reKnown.ReplaceAllString(s, `***`)
}

// 配置文件里一整行的 name = value；值可能含空格，所以删到行尾。
var reLine = regexp.MustCompile(`(?im)^([^\n]*?` + secretWord + `[^\n=:]*[=:][ \t]*)[^\s"{\[][^\r\n]*`)

// Command 去掉命令行里疑似密钥的部分。规则宁可多删。
func Command(s string) string {
	if m := reSetx.FindStringSubmatchIndex(s); m != nil && !PlainEnv(s[m[4]:m[5]]) {
		s = s[:m[6]] + "***" + s[m[7]:]
	}
	s = reUserInfo.ReplaceAllString(s, `${1}***@`)
	s = reURLQuery.ReplaceAllString(s, `$1`)
	s = reBearer.ReplaceAllString(s, `${1}***`)
	s = reAssign.ReplaceAllString(s, `${1}***`)
	s = reFlag.ReplaceAllString(s, `${1}***`)
	return reKnown.ReplaceAllString(s, `***`)
}

// URL 只保留协议、主机和路径。
func URL(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}
