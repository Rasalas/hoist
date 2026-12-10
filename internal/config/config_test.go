package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseTOML(t *testing.T) {
	f, err := ParseTOML([]byte(`
default = "live"

[targets.live]
protocol = "SFTP"
host = "example.test"
user = "deploy"
remote_root = "/var/www"
password = "keychain:hoist/deploy@example.test"
ignore = ["/tests"]

[targets.stage]
env = "staging"
protocol = "ftp"
host = "stage.test"
user = "u"
remote_root = "/"
use_temp_file = false
tls_verify = false
`))
	if err != nil {
		t.Fatal(err)
	}
	live := f.Targets["live"]
	if live.Protocol != SFTP || live.EffectivePort() != 22 || !live.TempFile() || !live.IsLive() {
		t.Errorf("live target parsed wrong: %+v", live)
	}
	stage := f.Targets["stage"]
	if stage.EffectivePort() != 21 || stage.TempFile() || stage.VerifyTLS() || stage.IsLive() {
		t.Errorf("stage target parsed wrong: %+v", stage)
	}
	if got := live.URL(); got != "sftp://deploy@example.test:22/var/www" {
		t.Errorf("URL() = %q", got)
	}
}

func TestParseTOMLErrors(t *testing.T) {
	cases := map[string]string{
		"plaintext password": `[targets.a]
protocol="ftp"
host="h"
user="u"
remote_root="/"
password="hunter2"`,
		"unknown key": `[targets.a]
protocol="ftp"
host="h"
user="u"
remote_root="/"
pasword="env:X"`,
		"bad protocol": `[targets.a]
protocol="scp"
host="h"
user="u"`,
		"missing host": `[targets.a]
protocol="sftp"
user="u"`,
		"bad default": `default="x"
[targets.a]
protocol="sftp"
host="h"
user="u"`,
		"no targets":   `default=""`,
		"key on ftp":   "[targets.a]\nprotocol=\"ftp\"\nhost=\"h\"\nuser=\"u\"\nprivate_key=\"~/.ssh/id\"",
		"bad env":      "[targets.a]\nprotocol=\"ftp\"\nhost=\"h\"\nuser=\"u\"\nenv=\"prod\"",
		"plain phrase": "[targets.a]\nprotocol=\"sftp\"\nhost=\"h\"\nuser=\"u\"\npassphrase=\"x\"",
	}
	for name, in := range cases {
		if _, err := ParseTOML([]byte(in)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestParseVSCodeSingleObjectWithComments(t *testing.T) {
	in := `{
	// comment with "quotes"
	"name": "My Server",
	"host": "h.test", /* block */
	"protocol": "ftp",
	"port": 21,
	"username": "u",
	"password": "secret // not a comment",
	"remotePath": "/httpdocs/",
	"uploadOnSave": true,
	"useTempFile": false,
	"ignoreFile": ".gitignore",
	"ignore": [".vscode", ".git",],
}`
	ts, def, warns, err := ParseVSCode([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 1 || def != "" {
		t.Fatalf("got %d targets, default %q", len(ts), def)
	}
	tg := ts[0]
	if tg.Name != "my-server" || tg.Protocol != FTP || tg.PlainPassword != "secret // not a comment" || tg.TempFile() {
		t.Errorf("unexpected target %+v", tg)
	}
	if tg.RemoteRoot != "/httpdocs/" || tg.IgnoreFile != ".gitignore" || len(tg.Ignore) != 2 {
		t.Errorf("unexpected paths %+v", tg)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "plaintext password") {
		t.Errorf("warnings = %v", warns)
	}
}

func TestParseVSCodeArrayWithContextAndSecure(t *testing.T) {
	in := `[
	{"name": "Shop", "context": "public", "host": "a.test", "protocol": "ftp", "secure": true,
	 "secureOptions": {"rejectUnauthorized": false}, "username": "u", "password": null, "remotePath": "/"},
	{"name": "Shop", "host": "b.test", "protocol": "ftp", "secure": "implicit", "username": "u", "remotePath": "/"},
	{"host": "c.test", "username": "u", "privateKeyPath": "~/.ssh/id", "passphrase": true, "remotePath": "www"}
]`
	ts, _, warns, err := ParseVSCode([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 3 || len(warns) != 0 {
		t.Fatalf("targets=%d warns=%v", len(ts), warns)
	}
	if ts[0].Name != "shop" || ts[0].Protocol != FTPS || ts[0].VerifyTLS() || ts[0].LocalRoot != "public" || ts[0].PlainPassword != "" {
		t.Errorf("first: %+v", ts[0])
	}
	if ts[1].Name != "shop-2" || ts[1].Protocol != FTPSImplicit || ts[1].EffectivePort() != 990 {
		t.Errorf("second: %+v", ts[1])
	}
	if ts[2].Name != "config-3" || ts[2].Protocol != SFTP || !ts[2].AskPassphrase || ts[2].PrivateKey != "~/.ssh/id" {
		t.Errorf("third: %+v", ts[2])
	}
	if got := ts[2].URL(); got != "sftp://u@c.test:22/~/www" {
		t.Errorf("relative URL = %q", got)
	}
	at := &Target{Protocol: FTP, User: "web@acme-shop.invalid", Host: "192.0.2.10", RemoteRoot: "/"}
	if got := at.URL(); got != "ftp://web%40acme-shop.invalid@192.0.2.10:21/" {
		t.Errorf("user with @: URL() = %q", got)
	}
}

func TestParseVSCodeProfiles(t *testing.T) {
	in := `{
	"protocol": "sftp", "username": "u", "remotePath": "/base",
	"profiles": {
		"prod": {"host": "prod.test", "password": "env:PROD_PW"},
		"dev":  {"host": "dev.test", "remotePath": "/dev"}
	},
	"defaultProfile": "prod"
}`
	ts, def, _, err := ParseVSCode([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if def != "prod" || len(ts) != 2 {
		t.Fatalf("def=%q n=%d", def, len(ts))
	}
	if ts[0].Name != "dev" || ts[0].RemoteRoot != "/dev" || ts[0].Host != "dev.test" {
		t.Errorf("dev: %+v", ts[0])
	}
	if ts[1].Name != "prod" || ts[1].RemoteRoot != "/base" || ts[1].Password != "env:PROD_PW" {
		t.Errorf("prod: %+v", ts[1])
	}
}

func TestParseVSCodeErrors(t *testing.T) {
	for _, in := range []string{`"x"`, `[1]`, `{"protocol":"ftp"}`, `{broken`} {
		if _, _, _, err := ParseVSCode([]byte(in)); err == nil {
			t.Errorf("expected error for %s", in)
		}
	}
}

func TestLoadPrefersHoistTOMLAndSearchesUpward(t *testing.T) {
	root := t.TempDir()
	must(t, os.Mkdir(filepath.Join(root, ".git"), 0o755))
	must(t, os.MkdirAll(filepath.Join(root, ".vscode"), 0o755))
	must(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, ".vscode", "sftp.json"), []byte(`{"host":"v.test","username":"u"}`), 0o644))

	p, err := Load(filepath.Join(root, "a", "b"), "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != filepath.Join(".vscode", "sftp.json") || p.Targets[0].Host != "v.test" {
		t.Fatalf("expected sftp.json, got %s", p.Source)
	}

	writeCfg(t, root, FileName, "[targets.x]\nprotocol=\"sftp\"\nhost=\"t.test\"\nuser=\"u\"\n")
	p, err = Load(filepath.Join(root, "a"), "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != FileName || p.Root != root {
		t.Fatalf("expected .hoist/config.toml at root, got %s in %s", p.Source, p.Root)
	}
	tg, err := p.Target("")
	if err != nil || tg.Name != "x" {
		t.Fatalf("Target() = %v, %v", tg, err)
	}
	if _, err := p.Target("nope"); err == nil {
		t.Error("expected unknown target error")
	}
}

func TestLoadStopsAtGitRoot(t *testing.T) {
	outer := t.TempDir()
	writeCfg(t, outer, FileName, "[targets.x]\nprotocol=\"sftp\"\nhost=\"h\"\nuser=\"u\"\n")
	repo := filepath.Join(outer, "repo")
	must(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o755))
	if _, err := Load(repo, ""); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestToFileDropsPlaintextAndRoundTrips(t *testing.T) {
	ts, def, _, err := ParseVSCode([]byte(`{"name":"s","host":"h.test","protocol":"ftp","username":"u","password":"pw","passphrase":"pp","remotePath":"/r"}`))
	if err != nil {
		t.Fatal(err)
	}
	f := ToFile(&Project{Targets: ts, Default: def})
	data, err := Encode(f)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"pw"`) || strings.Contains(string(data), `"pp"`) {
		t.Fatalf("plaintext secret written:\n%s", data)
	}
	back, err := ParseTOML(data)
	if err != nil {
		t.Fatalf("re-parse: %v\n%s", err, data)
	}
	if got := back.Targets["s"].Password; got != "keychain:hoist/u@h.test" {
		t.Errorf("password ref = %q", got)
	}
}

func TestStripJSONC(t *testing.T) {
	got := string(StripJSONC([]byte(`{"a": "x//y", // c
"b": [1, 2, ], /* z */ }`)))
	want := "{\"a\": \"x//y\", \n\"b\": [1, 2 ]  }"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeCfg(t *testing.T, root, name, content string) {
	t.Helper()
	p := filepath.Join(root, name)
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(t, os.WriteFile(p, []byte(content), 0o644))
}

func TestLocalOverridesMergeOverConfig(t *testing.T) {
	root := t.TempDir()
	writeCfg(t, root, FileName, `default = "prod"
[targets.prod]
protocol = "sftp"
host = "h.test"
user = "deploy"
remote_root = "/var/www"
password = "keychain:hoist/deploy@h.test"
ignore = ["/tests"]
include = ["vendor/**"]
`)
	writeCfg(t, root, LocalFileName, `default = "mine"
[targets.prod]
password = "env:MY_PW"
ignore = ["*.md"]

[targets.mine]
env = "dev"
protocol = "ftp"
host = "dev.test"
user = "me"
`)
	p, err := Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Local != LocalFileName || p.Default != "mine" || len(p.Targets) != 2 {
		t.Fatalf("project = %+v", p)
	}
	prod, _ := p.Target("prod")
	if prod.Password != "env:MY_PW" || prod.User != "deploy" || prod.RemoteRoot != "/var/www" {
		t.Errorf("scalar merge wrong: %+v", prod)
	}
	if strings.Join(prod.Ignore, ",") != "*.md" || strings.Join(prod.Include, ",") != "vendor/**" {
		t.Errorf("arrays must be replaced, not appended: ignore=%v include=%v", prod.Ignore, prod.Include)
	}
	// An explicit --config pointing at the committed file still merges the local one.
	p, err = Load(t.TempDir(), filepath.Join(root, FileName))
	if err != nil || p.Root != root || p.Local == "" {
		t.Fatalf("explicit load: %+v, %v", p, err)
	}
}

func TestLocalOverrideErrorsNameTheFile(t *testing.T) {
	root := t.TempDir()
	writeCfg(t, root, FileName, "[targets.a]\nprotocol=\"sftp\"\nhost=\"h\"\nuser=\"u\"\n")
	writeCfg(t, root, LocalFileName, "[targets.a]\npasword=\"env:X\"\n")
	if _, err := Load(root, ""); err == nil || !strings.Contains(err.Error(), "config.local.toml") || !strings.Contains(err.Error(), "pasword") {
		t.Fatalf("err = %v", err)
	}
	// A plaintext password introduced by the override is still rejected.
	writeCfg(t, root, LocalFileName, "[targets.a]\npassword=\"hunter2\"\n")
	if _, err := Load(root, ""); err == nil || !strings.Contains(err.Error(), "reference") {
		t.Fatalf("err = %v", err)
	}
}

func TestLocalWithoutConfigIsIgnoredWithWarning(t *testing.T) {
	root := t.TempDir()
	writeCfg(t, root, VSCodeFile, `{"host":"v.test","username":"u"}`)
	writeCfg(t, root, LocalFileName, "[targets.a]\npassword=\"env:X\"\n")
	p, err := Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "ignored") {
		t.Errorf("warnings = %v", p.Warnings)
	}
}

func TestTLSServerName(t *testing.T) {
	if _, err := ParseTOML([]byte("[targets.a]\nprotocol = \"sftp\"\nhost = \"h\"\nuser = \"u\"\nremote_root = \"/\"\ntls_server_name = \"x\"\n")); err == nil {
		t.Error("tls_server_name on an sftp target should be rejected")
	}
	f, err := ParseTOML([]byte("[targets.a]\nprotocol = \"ftps\"\nhost = \"192.0.2.10\"\nuser = \"u\"\nremote_root = \"/\"\ntls_server_name = \"ftp.provider.invalid\"\n"))
	if err != nil || f.Targets["a"].TLSServerName != "ftp.provider.invalid" {
		t.Fatalf("%v %+v", err, f)
	}
}

func TestStrategyKey(t *testing.T) {
	base := "[targets.web]\nprotocol = \"sftp\"\nhost = \"h.example.invalid\"\nuser = \"u\"\nremote_root = \"/www\"\n"
	for _, v := range []string{"auto", "filephase"} {
		if _, err := ParseTOML([]byte(base + "strategy = \"" + v + "\"\n")); err != nil {
			t.Errorf("strategy %q: %v", v, err)
		}
	}
	if _, err := ParseTOML([]byte(base + "strategy = \"rsync\"\n")); err == nil || !strings.Contains(err.Error(), "unknown strategy") {
		t.Errorf("unknown strategy: %v", err)
	}
}

func TestLayoutRoots(t *testing.T) {
	ft := &Target{Protocol: SFTP, RemoteRoot: "/www"}
	if ft.MetaRoot() != "/www" || ft.LiveRoot() != "/www" || ft.SharedRoot() != "" || ft.WebRoot() != "/www" {
		t.Errorf("filephase: %q %q %q %q", ft.MetaRoot(), ft.LiveRoot(), ft.SharedRoot(), ft.WebRoot())
	}
	ft.PublicDir = "public"
	if ft.WebRoot() != "/www/public" {
		t.Errorf("web root %q", ft.WebRoot())
	}
	rt := &Target{Protocol: SFTP, RemoteRoot: "app", Strategy: StrategyReleases, PublicDir: "public"}
	if rt.MetaRoot() != "app" || rt.LiveRoot() != "app/current" || rt.SharedRoot() != "app/shared" || rt.WebRoot() != "app/current/public" {
		t.Errorf("releases: %q %q %q %q", rt.MetaRoot(), rt.LiveRoot(), rt.SharedRoot(), rt.WebRoot())
	}
}

func TestPublicDir(t *testing.T) {
	base := "[targets.web]\nprotocol = \"sftp\"\nhost = \"h.example.invalid\"\nuser = \"u\"\nremote_root = \"/www\"\n"
	for _, v := range []string{"public", "web/public", "public/"} {
		if _, err := ParseTOML([]byte(base + "public_dir = \"" + v + "\"\n")); err != nil {
			t.Errorf("public_dir %q: %v", v, err)
		}
	}
	for _, v := range []string{"/public", "../public", ".", "a/../b", `a\\b`} {
		if _, err := ParseTOML([]byte(base + "public_dir = \"" + v + "\"\n")); err == nil {
			t.Errorf("public_dir %q accepted", v)
		}
	}
}
