package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	root := realTemp(t)
	must(t, os.Mkdir(filepath.Join(root, ".git"), 0o755))
	must(t, os.MkdirAll(filepath.Join(root, ".vscode"), 0o755))
	must(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, ".vscode", "sftp.json"), []byte(`{"host":"v.test","username":"u"}`), 0o644))

	p, err := Load(filepath.Join(root, "a", "b"), "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != VSCodeFile || p.Targets[0].Host != "v.test" {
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
	root := realTemp(t)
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
	root := realTemp(t)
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
	root := realTemp(t)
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

const sshBase = "[targets.app]\nprotocol = \"ssh\"\nhost = \"shop.example.invalid\"\nremote_root = \"app\"\n"

func TestSSHTargets(t *testing.T) {
	f, err := ParseTOML([]byte(sshBase))
	if err != nil {
		t.Fatal(err)
	}
	a := f.Targets["app"]
	if !a.IsReleases() || a.EffectivePort() != 22 || a.Endpoint().Port != 0 || a.Login() != "shop.example.invalid" || a.Keep() != 5 {
		t.Errorf("%+v releases=%v port=%d", a, a.IsReleases(), a.EffectivePort())
	}
	f, err = ParseTOML([]byte(sshBase + "strategy = \"filephase\"\nport = 2223\nuser = \"deploy\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a := f.Targets["app"]; a.IsReleases() || a.Endpoint().Port != 2223 || a.LiveRoot() != "app" {
		t.Errorf("filephase over ssh: %+v", a)
	}
	full := sshBase + `env = "staging"
strategy = "releases"
shared = [".env", "storage/"]
keep_releases = 3
public_dir = "public"
docroot = "~/public_html"
transfer = "tar"
php = "/usr/bin/php8.3"
composer = "php8.3 ~/bin/composer.phar"
opcache_reset = "cachetool opcache:reset"

[targets.app.build]
tasks = ["composer:install", "assets"]
cache = ["node_modules"]
include = ["/public/build/"]
env = { VITE_APP_NAME = "Shop", SENTRY_TOKEN = "env:SENTRY_TOKEN" }

[targets.app.tasks]
before_switch = ["laravel:migrate"]
after_switch = ["laravel:optimize", "opcache:reset", "notify"]
after_rollback = ["laravel:cache:clear"]

[tasks.assets]
run = "npm ci && npm run build"
where = "local"
timeout = "15m"

[tasks.notify]
run = "curl -fsS https://hooks.example.invalid/deployed"
on_failure = "warn"
`
	f, err = ParseTOML([]byte(full))
	if err != nil {
		t.Fatal(err)
	}
	a = f.Targets["app"]
	if a.Keep() != 3 || a.SharedRoot() != "app/shared" || a.WebRoot() != "app/current/public" || a.DocrootPath() != "public_html" ||
		len(a.Build.Tasks) != 2 || a.Build.Env["SENTRY_TOKEN"] != "env:SENTRY_TOKEN" || len(a.Tasks.AfterSwitch) != 3 {
		t.Errorf("%+v", a)
	}
	if k := f.Tasks["assets"]; k.TimeoutDuration().Minutes() != 15 || !k.RunsLocal() {
		t.Errorf("assets %+v", k)
	}
	if k := f.Tasks["notify"]; k.TimeoutDuration() != DefaultTaskTimeout || k.RunsLocal() {
		t.Errorf("notify %+v", k)
	}
}

func TestSSHTargetErrors(t *testing.T) {
	ftp := "[targets.app]\nprotocol = \"ftps\"\nhost = \"h.invalid\"\nuser = \"u\"\n"
	cases := map[string]struct{ cfg, want string }{
		"releases on sftp":     {strings.Replace(sshBase, `"ssh"`, `"sftp"`, 1) + "user = \"u\"\nstrategy = \"releases\"\n", "needs protocol"},
		"user on sftp":         {strings.Replace(sshBase, `"ssh"`, `"sftp"`, 1), "user is required"},
		"shared on ftp":        {ftp + "shared = [\".env\"]\n", "only applies to release targets"},
		"build on filephase":   {sshBase + "strategy = \"filephase\"\n[targets.app.build]\ntasks = []\n", "only applies to release targets"},
		"run on ftp":           {ftp + "url = \"https://shop.example.invalid\"\n[targets.app.tasks]\nafter_switch = [\"x\"]\n[tasks.x]\nrun = \"make\"\n", "has no shell"},
		"composer on sftp":     {ftp + "url = \"https://shop.example.invalid\"\n[targets.app.tasks]\nafter_switch = [\"composer:install\"]\n", "deploy vendor/ with include"},
		"agent without url":    {ftp + "[targets.app.tasks]\nafter_switch = [\"laravel:migrate\"]\n", "needs url"},
		"php task without url": {ftp + "[targets.app.tasks]\nafter_switch = [\"x\"]\n[tasks.x]\nphp = \"warm.php\"\n", "needs url"},
		"run and php":          {sshBase + "[tasks.x]\nrun = \"x\"\nphp = \"x.php\"\n", "one of run, php and artisan"},
		"php outside":          {sshBase + "[tasks.x]\nphp = \"../x.php\"\n", "inside the project"},
		"php not php":          {sshBase + "[tasks.x]\nphp = \"warm.sh\"\n", ".php file"},
		"artisan quote":        {sshBase + "[tasks.x]\nartisan = \"cache:forget 'a\"\n", "unbalanced"},
		"local artisan":        {sshBase + "[tasks.x]\nartisan = \"about\"\nwhere = \"local\"\n", "needs run"},
		"php on sftp":          {strings.Replace(sshBase, `"ssh"`, `"sftp"`, 1) + "user = \"u\"\nphp = \"php\"\n", "needs protocol"},
		"keep zero":            {sshBase + "keep_releases = 0\n", "at least 1"},
		"shared outside":       {sshBase + "shared = [\"../x\"]\n", "plain path"},
		"shared hoist":         {sshBase + "shared = [\".hoist/x\"]\n", "outside .hoist"},
		"shared overlap":       {sshBase + "shared = [\"storage/\", \"storage/logs/\"]\n", "overlap"},
		"docroot in root":      {sshBase + "docroot = \"app/public\"\n", "outside remote_root"},
		"docroot home":         {sshBase + "docroot = \"~\"\n", "web folder"},
		"transfer":             {sshBase + "transfer = \"scp\"\n", "unknown transfer"},
		"rsync with password":  {sshBase + "transfer = \"rsync\"\npassword = \"env:PW\"\n", "needs key or agent"},
		"env name":             {sshBase + "[targets.app.build]\nenv = { \"A-B\" = \"x\" }\n", "variable name"},
		"unknown task":         {sshBase + "[targets.app.tasks]\nafter_switch = [\"nope\"]\n", "neither a built-in"},
		"remote task in build": {sshBase + "[targets.app.build]\ntasks = [\"x\"]\n[tasks.x]\nrun = \"make\"\n", "where = \"local\""},
		"builtin in build":     {sshBase + "[targets.app.build]\ntasks = [\"laravel:migrate\"]\n", "needs the server"},
		"warn before switch":   {sshBase + "[targets.app.tasks]\nbefore_switch = [\"x\"]\n[tasks.x]\nrun = \"make\"\non_failure = \"warn\"\n", "only after_switch"},
		"builtin before swap":  {sshBase + "strategy = \"filephase\"\n[targets.app.tasks]\nbefore_switch = [\"laravel:migrate\"]\n", "not in place yet"},
		"opcache without way":  {sshBase + "[targets.app.tasks]\nafter_switch = [\"opcache:reset\"]\n", "needs opcache_reset"},
		"twice":                {sshBase + "[targets.app.tasks]\nafter_switch = [\"laravel:optimize\", \"laravel:optimize\"]\n", "twice"},
		"task without run":     {sshBase + "[tasks.x]\nwhere = \"local\"\n", "run is required"},
		"task colon":           {sshBase + "[tasks.\"npm:build\"]\nrun = \"x\"\n", "reserved"},
		"builtin name":         {sshBase + "[tasks.doctor]\nrun = \"x\"\n", "built-in task has that name"},
		"bad timeout":          {sshBase + "[tasks.x]\nrun = \"x\"\ntimeout = \"10\"\n", "duration"},
		"bad where":            {sshBase + "[tasks.x]\nrun = \"x\"\nwhere = \"both\"\n", "unknown where"},
		"bad on_failure":       {sshBase + "[tasks.x]\nrun = \"x\"\non_failure = \"ignore\"\n", "unknown on_failure"},
		"unknown task key":     {sshBase + "[tasks.x]\nrun = \"x\"\nretries = 2\n", "unknown keys"},
		"unknown build key":    {sshBase + "[targets.app.build]\ntask = []\n", "unknown keys"},
	}
	for name, c := range cases {
		if _, err := ParseTOML([]byte(c.cfg)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
	// Targets without a shell run built-ins, php and artisan tasks through the agent (ADR 052).
	agent := ftp + "url = \"https://shop.example.invalid\"\n[targets.app.tasks]\nafter_switch = [\"laravel:migrate\", \"opcache:reset\", \"warm\", \"seed\", \"doctor\"]\n" +
		"[tasks.warm]\nphp = \"deploy/warm.php\"\n[tasks.seed]\nartisan = \"db:seed --class='CouponSeeder'\"\n"
	if _, err := ParseTOML([]byte(agent)); err != nil {
		t.Errorf("agent tasks: %v", err)
	}
	// With url, hoist resets OPcache through a single-use script (ADR 042).
	if _, err := ParseTOML([]byte(sshBase + "url = \"https://shop.example.invalid\"\n[targets.app.tasks]\nafter_switch = [\"opcache:reset\"]\n")); err != nil {
		t.Errorf("opcache with url: %v", err)
	}
}

func TestDeleteLimits(t *testing.T) {
	ftp := "[targets.app]\nprotocol = \"ftps\"\nhost = \"h.invalid\"\nuser = \"u\"\n"
	for cfg, want := range map[string][2]int{"": {50, 20}, "max_deletes = 0\nmax_deletes_percent = 0\n": {0, 0}, "max_deletes = 500\nmax_deletes_percent = 100\n": {500, 100}} {
		f, err := ParseTOML([]byte(ftp + cfg))
		if err != nil {
			t.Fatal(err)
		}
		if n, p := f.Targets["app"].DeleteLimits(); n != want[0] || p != want[1] {
			t.Errorf("%q: %d %d", cfg, n, p)
		}
	}
	for cfg, want := range map[string]string{"max_deletes = -1\n": "max_deletes must be", "max_deletes_percent = 101\n": "between 0 (off) and 100", "max_deletes_percent = -5\n": "between 0"} {
		if _, err := ParseTOML([]byte(ftp + cfg)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", cfg, err)
		}
	}
}

// realTemp is a temp folder as git reports it (macOS: /private/var).
func realTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// A project reached through a link has its real path as root, like git's.
func TestLoadThroughALinkedFolder(t *testing.T) {
	root := realTemp(t)
	writeCfg(t, root, FileName, "[targets.x]\nprotocol=\"sftp\"\nhost=\"t.test\"\nuser=\"u\"\n")
	link := filepath.Join(realTemp(t), "shop")
	if err := os.Symlink(root, link); err != nil {
		t.Skip(err)
	}
	for _, c := range [][2]string{{link, ""}, {t.TempDir(), filepath.Join(link, FileName)}} {
		p, err := Load(c[0], c[1])
		if err != nil || p.Root != root || p.Source != FileName {
			t.Errorf("Load(%s, %q) = %+v, %v; want root %s", c[0], c[1], p, err, root)
		}
	}
}

func TestConnectionKeys(t *testing.T) {
	cfg := `[targets.app]
protocol = "sftp"
host = "shop.example.invalid"
user = "deploy"
remote_root = "/var/www/shop"
connect_timeout = "45s"
ssh_config = "~/.ssh/config.work"
agent = "~/.1password/agent.sock"
interactive_auth = true

[[targets.app.jump]]
host = "bastion.example.invalid"
user = "jump"
password = "env:JUMP_PW"

[[targets.app.jump]]
host = "inner.example.invalid"
port = 2222
private_key = "~/.ssh/inner"
passphrase = "keychain:hoist/inner"
interactive_auth = true
`
	f, err := ParseTOML([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	a := f.Targets["app"]
	if a.Timeout() != 45*time.Second || a.SSHConfig != "~/.ssh/config.work" || a.Agent == "" || !a.InteractiveAuth {
		t.Errorf("%+v", a)
	}
	if len(a.Jumps) != 2 || a.Jumps[0].Login() != "jump@bastion.example.invalid" || a.Jumps[1].Login() != "inner.example.invalid:2222" || !a.Jumps[1].InteractiveAuth {
		t.Errorf("jumps %+v", a.Jumps)
	}
	if (&Target{}).Timeout() != DefaultConnectTimeout {
		t.Error("default timeout")
	}
	// The encoder writes the jumps back as an array of tables.
	out, err := Encode(f)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(out), "[[targets.app.jump]]") != 2 {
		t.Errorf("encoded:\n%s", out)
	}
	if _, err := ParseTOML(out); err != nil {
		t.Errorf("round trip: %v", err)
	}

	ftp := "[targets.app]\nprotocol = \"ftps\"\nhost = \"h.invalid\"\nuser = \"u\"\n"
	sftp := "[targets.app]\nprotocol = \"sftp\"\nhost = \"h.invalid\"\nuser = \"u\"\n"
	cases := map[string]struct{ cfg, want string }{
		"agent on ftp":       {ftp + "agent = \"/tmp/a\"\n", "only applies to sftp and ssh"},
		"jump on ftp":        {ftp + "[[targets.app.jump]]\nhost = \"j\"\n", "only applies to sftp and ssh"},
		"interactive on ftp": {ftp + "interactive_auth = true\n", "only applies to sftp and ssh"},
		"ssh_config on ftp":  {ftp + "ssh_config = \"/x\"\n", "only applies to sftp and ssh"},
		"relative config":    {sftp + "ssh_config = \"ssh/config\"\n", "absolute path"},
		"pageant":            {sftp + "agent = \"pageant\"\n", "Pageant"},
		"bad timeout":        {sftp + "connect_timeout = \"10000\"\n", "duration"},
		"jump without host":  {sftp + "[[targets.app.jump]]\nuser = \"j\"\n", "needs a host"},
		"jump plaintext pw":  {sftp + "[[targets.app.jump]]\nhost = \"j\"\npassword = \"hunter2\"\n", "must be a reference"},
		"jump unknown key":   {sftp + "[[targets.app.jump]]\nhost = \"j\"\nhop = 1\n", "unknown keys"},
	}
	for name, c := range cases {
		if _, err := ParseTOML([]byte(c.cfg)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
	// connect_timeout applies to FTP too.
	if _, err := ParseTOML([]byte(ftp + "connect_timeout = \"5s\"\n")); err != nil {
		t.Error(err)
	}
}

func TestSplitArgs(t *testing.T) {
	for in, want := range map[string][]string{
		"migrate --force":                 {"migrate", "--force"},
		`db:seed --class='Coupon Seeder'`: {"db:seed", "--class=Coupon Seeder"},
		`cache:forget "a b" c\ d  `:       {"cache:forget", "a b", "c d"},
		`about ""`:                        {"about", ""},
		`x 'it''s'`:                       {"x", "its"},
		"tinker --execute=\"echo 'hi';\"": {"tinker", "--execute=echo 'hi';"},
		`x "a\"b"`:                        {"x", `a"b`},
		"  queue:restart":                 {"queue:restart"},
		"migrate\t--step":                 {"migrate", "--step"},
		`x 'back\slash'`:                  {"x", `back\slash`},
		`x $HOME`:                         {"x", "$HOME"},
		`x a"b"c`:                         {"x", "abc"},
		`x \'`:                            {"x", "'"},
		`about`:                           {"about"},
	} {
		got, err := SplitArgs(in)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("SplitArgs(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "   ", `x 'a`, `x "a`, `x \`} {
		if _, err := SplitArgs(in); err == nil {
			t.Errorf("SplitArgs(%q) accepted", in)
		}
	}
}
