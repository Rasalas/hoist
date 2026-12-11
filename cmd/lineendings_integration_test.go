//go:build integration

package cmd

import (
	"context"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/testservers"
)

// Every server keeps the bytes of a CRLF copy (binary transfers), so verify
// accepts it, push replaces it, rollback brings it back and pull merges it.
func TestLiveLineEndings(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		dir, root := liveProject(t, s)
		git(t, dir, "config", "core.autocrlf", "false")
		commitChange(t, dir, "shop.php", shopBase)
		h := "--trust-host-key"
		ok := func(args ...string) string {
			t.Helper()
			out, errOut, code := run(t, dir, append(args, h)...)
			if code != 0 {
				t.Fatalf("%v: code %d\n%s\n%s", args, code, out, errOut)
			}
			return out
		}
		ok("push", "--yes", "--all")
		srv := liveClient(t, s, root)
		put := func(content string) {
			t.Helper()
			if err := srv.Upload(context.Background(), strings.NewReader(content), root+"/shop.php"); err != nil {
				t.Fatal(err)
			}
		}

		put(crlf(shopBase))
		if got := srv.get(t, "shop.php"); got != crlf(shopBase) {
			t.Fatalf("the server changed the bytes: %q", got)
		}
		if out := ok("verify"); !strings.Contains(out, "1 of them with other line endings") {
			t.Errorf("verify:\n%s", out)
		}

		commitChange(t, dir, "shop.php", shopNew)
		if out := ok("push", "--yes"); !strings.Contains(out, "differs only in line endings (CRLF)") {
			t.Errorf("push:\n%s", out)
		}
		if got := srv.get(t, "shop.php"); got != shopNew {
			t.Errorf("after the push %q", got)
		}
		ok("rollback", "--yes")
		if got := srv.get(t, "shop.php"); got != crlf(shopBase) {
			t.Errorf("after the rollback %q", got)
		}
		ok("push", "--yes")

		put(crlf(strings.Replace(shopNew, "$vat = 19", "$vat = 7", 1)))
		write(t, dir, "shop.php", strings.Replace(shopNew, "array_sum", "cart_sum", 1))
		ok("pull")
		want := strings.NewReplacer("$vat = 19", "$vat = 7", "array_sum", "cart_sum").Replace(shopNew)
		if got := readLocal(t, dir, "shop.php"); got != want {
			t.Errorf("pulled %q", got)
		}
	})
}
