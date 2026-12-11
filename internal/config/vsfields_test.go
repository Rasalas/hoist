package config

import (
	"strings"
	"testing"
	"time"
)

func TestVSCodeFieldsAreSorted(t *testing.T) {
	in := `{
	"$schema": "https://example.invalid/sftp.schema.json",
	"name": "Shop", "protocol": "sftp", "host": "shop.example.invalid", "username": "deploy",
	"remotePath": "/var/www/shop", "privateKeyPath": "~/.ssh/shop", "passphrase": true,
	"connectTimeout": 15000, "sshConfigPath": "~/.ssh/config.work", "agent": "/run/agent.sock",
	"interactiveAuth": true,
	"uploadOnSave": true, "watcher": {"files": "**/*", "autoUpload": true}, "downloadOnOpen": "confirm",
	"syncOption": {"delete": true}, "remoteExplorer": {"order": 1}, "openSsh": true, "sshCustomParams": "-A",
	"concurrency": 2, "limitOpenFilesOnRemote": true, "remoteTimeOffsetInHours": 2,
	"filePerm": 644, "dirPerm": 755, "algorithms": {"kex": ["diffie-hellman-group1-sha1"]},
	"remotepath": "/typo", "uplodOnSave": true
}`
	ts, _, warns, err := ParseVSCode([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	tg := ts[0]
	if tg.Timeout() != 15*time.Second || tg.ConnectTimeout != "15s" || tg.SSHConfig != "~/.ssh/config.work" || tg.Agent != "/run/agent.sock" ||
		!tg.InteractiveAuth || tg.PrivateKey != "~/.ssh/shop" || tg.RemoteRoot != "/var/www/shop" {
		t.Errorf("target %+v", tg)
	}
	want := []string{"concurrency", "downloadOnOpen", "limitOpenFilesOnRemote", "openSsh", "remoteExplorer", "remoteTimeOffsetInHours",
		"sshCustomParams", "syncOption", "uploadOnSave", "watcher"}
	if strings.Join(tg.VSCodeIgnored, ",") != strings.Join(want, ",") {
		t.Errorf("ignored on purpose: %v", tg.VSCodeIgnored)
	}
	got := strings.Join(warns, "\n")
	for _, w := range []string{"algorithms is not honored", "dirPerm is not honored", "filePerm is not honored",
		`unknown field "remotepath" (did you mean "remotePath"?)`, `unknown field "uplodOnSave", which the VS Code SFTP extension does not document`} {
		if !strings.Contains(got, w) {
			t.Errorf("missing warning %q in\n%s", w, got)
		}
	}
	if len(warns) != 5 {
		t.Errorf("want 5 warnings, got %d:\n%s", len(warns), got)
	}
	for _, f := range want {
		if VSCodeReplaced(f) == "" {
			t.Errorf("%s has no reason", f)
		}
	}
}

func TestVSCodeFTPFields(t *testing.T) {
	in := `{"protocol": "ftp", "secure": true, "host": "ftp.example.invalid", "username": "web", "remotePath": "/",
	"secureOptions": {"rejectUnauthorized": false, "servername": "shared.example.invalid", "ca": "-----BEGIN"},
	"privateKeyPath": "~/.ssh/id", "agent": "/run/a.sock", "passive": true, "connectTimeout": 0}`
	ts, _, warns, err := ParseVSCode([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	tg := ts[0]
	if tg.Protocol != FTPS || tg.VerifyTLS() || tg.TLSServerName != "shared.example.invalid" || tg.PrivateKey != "" || tg.Agent != "" {
		t.Errorf("target %+v", tg)
	}
	got := strings.Join(warns, "\n")
	for _, w := range []string{"secureOptions.ca is not honored", "privateKeyPath only applies to protocol sftp", "agent only applies to protocol sftp",
		"connectTimeout must be more than 0"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing warning %q in\n%s", w, got)
		}
	}
	if len(warns) != 4 || strings.Join(tg.VSCodeIgnored, ",") != "passive" {
		t.Errorf("warnings %v, ignored %v", warns, tg.VSCodeIgnored)
	}

	if _, _, _, err := ParseVSCode([]byte(`{"protocol": "ftp", "host": "h.invalid", "username": "u", "remotePath": "/", "hop": {"host": "x"}}`)); err == nil ||
		!strings.Contains(err.Error(), "hop only works with protocol sftp") {
		t.Errorf("hop on ftp: %v", err)
	}
	if _, _, _, err := ParseVSCode([]byte(`{"remote": "shop", "remotePath": "/"}`)); err == nil || !strings.Contains(err.Error(), "remotefs.remote") {
		t.Errorf("remote: %v", err)
	}
}

func TestVSCodeHop(t *testing.T) {
	single := `{
	"name": "target", "remotePath": "/path/in/target",
	"host": "hop.example.invalid", "username": "hopuser", "privateKeyPath": "~/.ssh/id_hop", "agent": "/run/a.sock",
	"hop": {"host": "target.example.invalid", "port": 2222, "username": "deploy", "password": "env:TARGET_PW", "interactiveAuth": true}
}`
	ts, _, warns, err := ParseVSCode([]byte(single))
	if err != nil {
		t.Fatal(err)
	}
	tg := ts[0]
	if len(warns) != 0 {
		t.Errorf("warnings %v", warns)
	}
	if tg.Host != "target.example.invalid" || tg.Port != 2222 || tg.User != "deploy" || tg.Password != "env:TARGET_PW" || tg.PrivateKey != "" ||
		tg.Agent != "" || !tg.InteractiveAuth || tg.RemoteRoot != "/path/in/target" {
		t.Errorf("target %+v", tg)
	}
	if len(tg.Jumps) != 1 {
		t.Fatalf("jumps %+v", tg.Jumps)
	}
	if j := tg.Jumps[0]; j.Host != "hop.example.invalid" || j.User != "hopuser" || j.PrivateKey != "~/.ssh/id_hop" || j.Agent != "/run/a.sock" || j.InteractiveAuth {
		t.Errorf("first hop %+v", j)
	}

	multi := `{
	"remotePath": "/srv", "host": "a.example.invalid", "username": "a", "password": "pa",
	"hop": [
		{"host": "b.example.invalid", "username": "b", "password": "pb", "connectTimeout": 5000, "interactiveAuth": ["123"]},
		{"host": "c.example.invalid", "username": "c", "password": "pc", "remotePath": "/ignored"}
	]
}`
	ts, _, warns, err = ParseVSCode([]byte(multi))
	if err != nil {
		t.Fatal(err)
	}
	tg = ts[0]
	if tg.Host != "c.example.invalid" || tg.PlainPassword != "pc" || len(tg.Jumps) != 2 || tg.Jumps[0].PlainPassword != "pa" ||
		tg.Jumps[1].Host != "b.example.invalid" || !tg.Jumps[1].InteractiveAuth || len(tg.Jumps[1].PlainAnswers) != 1 {
		t.Errorf("target %+v jumps %+v %+v", tg, tg.Jumps[0], tg.Jumps[1])
	}
	got := strings.Join(warns, "\n")
	for _, w := range []string{"default: plaintext password", "default: hop 1: plaintext password", "default: hop 2: plaintext password",
		"hop 1: connectTimeout is not honored", "hop 1: interactiveAuth holds answers in plaintext", "hop 2: remotePath is not honored"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing warning %q in\n%s", w, got)
		}
	}

	// hoist init --from-vscode keeps references only.
	f := ToFile(&Project{Targets: ts})
	ft := f.Targets["default"]
	if ft.Password != "keychain:hoist/c@c.example.invalid" || ft.Jumps[0].Password != "keychain:hoist/a@a.example.invalid" ||
		ft.Jumps[1].PlainAnswers != nil || !ft.Jumps[1].InteractiveAuth || ft.Jumps[0].PlainPassword != "" || ts[0].Jumps[0].PlainPassword != "pa" {
		t.Errorf("file target %+v jumps %+v %+v", ft, ft.Jumps[0], ft.Jumps[1])
	}
	out, err := Encode(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"pa", "pb", "pc", "123"} {
		if strings.Contains(string(out), `"`+secret+`"`) {
			t.Errorf("config.toml holds %q:\n%s", secret, out)
		}
	}
	if _, err := ParseTOML(out); err != nil {
		t.Errorf("round trip: %v\n%s", err, out)
	}

	refused := `{"host": "a.example.invalid", "username": "a", "remotePath": "/",
	"hop": {"host": "b.example.invalid", "username": "b", "privateKeyPath": "/home/a/.ssh/id_rsa"}}`
	if _, _, _, err := ParseVSCode([]byte(refused)); err == nil || !strings.Contains(err.Error(), "never reads keys from a server") ||
		!strings.Contains(err.Error(), "ProxyJump") {
		t.Errorf("key on the hop: %v", err)
	}
}
