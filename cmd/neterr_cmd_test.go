package cmd

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// sockErr is what a socket call returns, e.g. EADDRNOTAVAIL when the local
// address went away during a network change.
func sockErr(op string, e syscall.Errno) error {
	return &net.OpError{Op: op, Net: "tcp", Err: os.NewSyscallError(op, e)}
}

func TestVerifyExplainsANetworkFailure(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := remotetest.NewMem(map[string]string{"/www/index.php": "v1"}) // same size as HEAD's v2: downloaded
	fakeServerClient(t, &remotetest.Faults{Client: mem, OnDownload: func(string) error { return sockErr("read", syscall.EADDRNOTAVAIL) }})
	_, errOut, _, code := runExit(t, dir, "verify", "--plain")
	if code != exitFailure {
		t.Fatalf("code %d\n%s", code, errOut)
	}
	for _, want := range []string{
		"The connection to the server failed while downloading /www/index.php (tried 4 times)",
		"could not use its local network address (\"can't assign requested address\")",
		"Nothing on the server was changed.",
		"Check the network connection, VPN and firewall",
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(errOut, "read tcp") || strings.Contains(errOut, "read:") {
		t.Errorf("the raw error reached people:\n%s", errOut)
	}
	out, _, _ := run(t, dir, "verify", "--json")
	var doc struct{ Error string }
	if err := json.Unmarshal([]byte(out), &doc); err != nil || !strings.Contains(doc.Error, "read: "+syscall.EADDRNOTAVAIL.Error()) {
		t.Errorf("--json keeps the raw error: %q (%v)", doc.Error, err)
	}
}

func TestVerifyDoesNotRetryAMissingPermission(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := remotetest.NewMem(map[string]string{"/www/index.php": "v1"})
	calls := 0
	fakeServerClient(t, &remotetest.Faults{Client: mem, OnDownload: func(string) error { calls++; return os.ErrPermission }})
	_, errOut, _, code := runExit(t, dir, "verify", "--plain")
	if code != exitFailure || calls != 1 || strings.Contains(errOut, "connection") {
		t.Errorf("code %d after %d calls:\n%s", code, calls, errOut)
	}
}

func TestPushAfterANetworkFailureSaysTheLiveSiteIsUnchanged(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	mem := remotetest.NewMem(atBase())
	fakeServerClient(t, &remotetest.Faults{Client: mem, OnUpload: func(p string) error {
		if strings.Contains(p, "index.php.hoist-") {
			return sockErr("write", syscall.ECONNRESET)
		}
		return nil
	}})
	out, errOut, code := run(t, dir, "push", "--yes", "--plain")
	if code != exitFailure {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{
		"The connection to the server failed while uploading index.php (tried 4 times)",
		"The connection was closed, by the server or by something in between",
		"nothing on the server was changed; temp files were removed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s\n%s", want, out, errOut)
		}
	}
	if got := mustGet(t, mem, "/www/index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
}

func TestPushListsTempFilesItCouldNotRemove(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	write(t, dir, "about.php", "a")
	git(t, dir, "add", "about.php")
	git(t, dir, "commit", "-qm", "about")
	mem := remotetest.NewMem(atBase())
	fakeServerClient(t, &remotetest.Faults{Client: mem,
		OnUpload: func(p string) error {
			if strings.Contains(p, "index.php.hoist-") {
				return sockErr("write", syscall.ECONNRESET)
			}
			return nil
		},
		OnRemove: func(p string) error {
			if strings.Contains(p, ".hoist-") {
				return sockErr("write", syscall.EPIPE)
			}
			return nil
		}})
	out, errOut, code := run(t, dir, "push", "--yes", "--plain")
	if code != exitFailure {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	// index.php's upload broke off, so its temp file may exist too.
	if !strings.Contains(out, "the live site is unchanged; 2 temp files of this run could not be removed, hoist clean removes them") ||
		!strings.Contains(out, "/www/.about.php.hoist-") || !strings.Contains(out, "/www/.index.php.hoist-") {
		t.Errorf("stdout:\n%s", out)
	}
}

func TestPushRenameFailureSaysWhatIsLive(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	write(t, dir, "about.php", "a")
	git(t, dir, "add", "about.php")
	git(t, dir, "commit", "-qm", "about")
	mem := remotetest.NewMem(atBase())
	fakeServerClient(t, &remotetest.Faults{Client: mem, OnRename: func(from, to string) error {
		if to == "/www/index.php" {
			return sockErr("read", syscall.ETIMEDOUT)
		}
		return nil
	}})
	out, errOut, code := run(t, dir, "push", "--yes", "--plain")
	if code != exitFailure {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{
		"The connection to the server failed while renaming index.php into place",
		"the 1 file already swapped was restored from the backup; the live site is as before",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	if _, ok := mem.Get("/www/about.php"); ok {
		t.Error("about.php stayed live")
	}
}

func TestInitFromVSCodeCarriesTheTLSServerName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, dir, ".vscode/sftp.json", `{"name": "Shop", "host": "203.0.113.7", "protocol": "ftp", "username": "u", "remotePath": "/httpdocs",
		"secureOptions": {"servername": "ftp.provider.invalid"}}`)
	if _, errOut, code := run(t, dir, "init", "--from-vscode"); code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".hoist", "config.toml"))
	if err != nil || !strings.Contains(string(data), `tls_server_name = "ftp.provider.invalid"`) {
		t.Errorf("config.toml:\n%s %v", data, err)
	}
}
