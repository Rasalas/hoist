package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSetTLSServerNameKeepsTheFile(t *testing.T) {
	t.Parallel()
	in := `# acme-shop deploy targets
default = "live"

[targets.live] # the shop
protocol = "ftps"
host = "203.0.113.7"
user = "shop"
remote_root = "/htdocs"
# password comes from the keychain
password = "keychain:hoist/shop@203.0.113.7"

[targets."staging"]
protocol = "ftps"
host = "203.0.113.8"
user = "shop"
remote_root = "/staging"
tls_server_name = "old.provider.invalid"
`
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetTLSServerName(p, "live", "ftp.provider.invalid"); err != nil {
		t.Fatal(err)
	}
	if err := SetTLSServerName(p, "staging", "ftp.provider.invalid"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	want := `# acme-shop deploy targets
default = "live"

[targets.live] # the shop
protocol = "ftps"
host = "203.0.113.7"
user = "shop"
remote_root = "/htdocs"
# password comes from the keychain
password = "keychain:hoist/shop@203.0.113.7"
tls_server_name = "ftp.provider.invalid"

[targets."staging"]
protocol = "ftps"
host = "203.0.113.8"
user = "shop"
remote_root = "/staging"
tls_server_name = "ftp.provider.invalid"
`
	if string(got) != want {
		t.Errorf("got\n%s", got)
	}
	if fi, _ := os.Stat(p); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	if err := SetTLSServerName(p, "dev", "x.invalid"); !errors.Is(err, ErrNoTable) {
		t.Errorf("missing table: %v", err)
	}
}
