//go:build integration

package cmd

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/testservers"
)

func TestMassDeleteStopsOnFTPS(t *testing.T) {
	s := testservers.All[0] // pure-ftpd, TLS required
	dir, root := liveProject(t, s)
	for i := range 60 {
		write(t, dir, fmt.Sprintf("lib/%d.php", i), "x")
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "lib")
	if out, errOut, code := run(t, dir, "push", "--yes", "--all"); code != 0 {
		t.Fatalf("first push %d\n%s\n%s", code, out, errOut)
	}
	git(t, dir, "rm", "-rq", "lib")
	git(t, dir, "commit", "-qm", "drop lib")
	c := liveClient(t, s, root)
	libs := func() int {
		es, err := c.List(context.Background(), root+"/lib")
		if err != nil {
			return 0
		}
		return len(es)
	}

	out, errOut, code := run(t, dir, "push", "--yes", "--delete", "--force")
	if code != exitUsage || !strings.Contains(errOut, "refusing to delete 60 files (95 % of 63)") || libs() != 60 {
		t.Fatalf("code %d, %d lib files\n%s\n%s", code, libs(), out, errOut)
	}
	if out, errOut, code := run(t, dir, "push", "--yes", "--delete", "--allow-mass-delete"); code != 0 || libs() != 0 {
		t.Fatalf("allowed: code %d, %d lib files\n%s\n%s", code, libs(), out, errOut)
	}
}
