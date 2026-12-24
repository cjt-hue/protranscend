package redact

import (
	"strings"
	"testing"
)

func TestCommand(t *testing.T) {
	const s = "S3CRETvalue99"
	for _, in := range []string{
		`app.exe --token=` + s, `app.exe --token ` + s, `app.exe /password:` + s, `app.exe --my-api-key "` + s + `"`,
		`set DB_PASSWORD=` + s, `curl -H "Authorization: Bearer ` + s + `"`, `git clone https://me:` + s + `@host/x.git`,
		`curl https://host/a?sig=` + s, `x sk-abcdefghij` + s, `app --secret '` + s + `'`,
		`setx FOO ` + s, `"C:\Windows\system32\setx.exe" /m FOO "` + s + `"`, `setx FOO ` + s + ` /m`,
	} {
		if out := Command(in); strings.Contains(out, s) {
			t.Errorf("没有脱敏: %q -> %q", in, out)
		}
	}
	for _, in := range []string{
		`"C:\Program Files\Git\git-bash.exe" --cd-to-home`, `C:\Windows\system32\svchost.exe -k netsvcs -p`,
		`setx PATH "C:\a;C:\b"`, `setx /m JAVA_HOME C:\jdk8`, `msiexec /i C:\x\setup.msi /qn`,
	} {
		if out := Command(in); out != in {
			t.Errorf("误删: %q -> %q", in, out)
		}
	}
}

func TestURL(t *testing.T) {
	if got := URL("https://u:p@dl.example.com/a/b.exe?token=1#x"); got != "https://dl.example.com/a/b.exe" {
		t.Error(got)
	}
	if URL("about:internet") != "" {
		t.Error("非网址应为空")
	}
}

func TestFingerprint(t *testing.T) {
	a := Fingerprint([]byte("k1"), "v")
	if a != Fingerprint([]byte("k1"), "v") || a == Fingerprint([]byte("k2"), "v") || a == Fingerprint([]byte("k1"), "w") {
		t.Error("指纹应随密钥和内容变化")
	}
}

func TestScript(t *testing.T) {
	const s = "S3CRETvalue99"
	for _, in := range []string{
		`[Environment]::SetEnvironmentVariable('FOO', '` + s + `', 'User')`, `$env:FOO = "` + s + `"; npm i`, `export FOO=` + s + ` && x`,
		`Set-ItemProperty -Path HKCU:\Environment -Name FOO -Value ` + s, `reg add HKCU\Environment /v FOO /t REG_SZ /d "` + s + `" /f`,
		`echo '{"apiKey": "` + s + `"}' > a.json`,
	} {
		if out := Script(in); strings.Contains(out, s) {
			t.Errorf("没有脱敏: %q -> %q", in, out)
		}
	}
	for _, in := range []string{
		`[Environment]::SetEnvironmentVariable('Path', 'C:\a;C:\b', 'User')`, `$env:PATH = "C:\a"`, `npm install -g typescript`,
		`reg add HKCU\Environment /v PATH /d "C:\x" /f`,
	} {
		if out := Script(in); out != in {
			t.Errorf("误删: %q -> %q", in, out)
		}
	}
}

func TestText(t *testing.T) {
	const s = "S3CRETvalue99"
	for _, in := range []string{
		"//registry.npmjs.org/:_authToken=" + s, "password = my " + s + "\nx=1", `{"auths":{"a":{"auth":"` + s + `"}}}`,
		"<password>" + s + "</password>", "proxy=http://me:" + s + "@host:1", "OPENAI_API_KEY: " + s,
	} {
		if out := Text(in); strings.Contains(out, s) {
			t.Errorf("没有脱敏: %q -> %q", in, out)
		}
	}
	const keep = "[user]\n\tname = Ann\n[http]\n\tproxy = http://127.0.0.1:7890\n"
	if Text(keep) != keep {
		t.Errorf("误删: %q", Text(keep))
	}
}
