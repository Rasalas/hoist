package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func want(rel, content string) Want {
	return Want{Rel: rel, Remote: "www/" + rel, Size: int64(len(content)), Content: func() ([]byte, error) { return []byte(content), nil }}
}

func TestVerifyOverSeveralConnectionsKeepsTheOrder(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	var wants []Want
	for i := range 40 {
		rel := fmt.Sprintf("d%d/f%02d.php", i%5, i)
		files["www/"+rel] = "same"
		w := want(rel, "same")
		switch i % 4 {
		case 1:
			w = want(rel, "diff") // equal size, other content
		case 2:
			w = want(rel, "longer")
		case 3:
			delete(files, "www/"+rel)
		}
		wants = append(wants, w)
	}
	srv := remotetest.NewMem(files)
	var dials, downloads atomic.Int32
	conn := func() remote.Client {
		return &remotetest.Faults{Client: srv, OnDownload: func(string) error { downloads.Add(1); return nil }}
	}
	var last int
	checks, err := Verify(context.Background(), conn(), wants, VerifyOptions{Jobs: 4,
		Dial:     func(context.Context) (remote.Client, error) { dials.Add(1); return conn(), nil },
		Progress: func(done, total int) { last = done },
	})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus := []string{VerifyOK, VerifyDiffers, VerifyDiffers, VerifyMissing}
	for i, ch := range checks {
		if ch.Rel != wants[i].Rel || ch.Status != wantStatus[i%4] {
			t.Errorf("%d: %s %s, want %s %s", i, ch.Rel, ch.Status, wants[i].Rel, wantStatus[i%4])
		}
	}
	if d := dials.Load(); d > 3 {
		t.Errorf("dialled %d extra connections, want at most 3", d)
	}
	if n := downloads.Load(); n != 20 {
		t.Errorf("%d downloads, want 20 (equal sizes only)", n)
	}
	if last != len(wants) {
		t.Errorf("progress ended at %d of %d", last, len(wants))
	}
}

func TestVerifyContinuesWithFewerConnections(t *testing.T) {
	t.Parallel()
	srv := remotetest.NewMem(map[string]string{"www/a.txt": "a", "www/b.txt": "b", "www/c.txt": "c"})
	var warned []string
	checks, err := Verify(context.Background(), srv, []Want{want("a.txt", "a"), want("b.txt", "b"), want("c.txt", "c")}, VerifyOptions{Jobs: 4,
		Dial: func(context.Context) (remote.Client, error) {
			return nil, errors.New("421 too many connections from your address")
		},
		Warn: func(m string) { warned = append(warned, m) },
	})
	if err != nil || len(checks) != 3 {
		t.Fatalf("checks %v, err %v", checks, err)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "continuing with 1") {
		t.Errorf("warnings %q", warned)
	}
}

func TestVerifyStopsAtTheFirstError(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	var wants []Want
	for i := range 20 {
		rel := fmt.Sprintf("f%02d.txt", i)
		files["www/"+rel] = "x"
		wants = append(wants, want(rel, "x"))
	}
	srv := remotetest.NewMem(files)
	conn := func() remote.Client { return &remotetest.Faults{Client: srv, OnDownload: remotetest.FailOn("f07.txt")} }
	_, err := Verify(context.Background(), conn(), wants, VerifyOptions{Jobs: 3,
		Dial: func(context.Context) (remote.Client, error) { return conn(), nil }})
	if !errors.Is(err, remotetest.ErrInjected) {
		t.Errorf("err %v", err)
	}
}
