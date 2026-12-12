package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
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
	// Without the wait, the first connection may finish before another dials.
	dialled, once := make(chan struct{}), sync.Once{}
	c := &remotetest.Faults{Client: srv, OnDownload: func(string) error { <-dialled; return nil }}
	checks, err := Verify(context.Background(), c, []Want{want("a.txt", "a"), want("b.txt", "b"), want("c.txt", "c")}, VerifyOptions{Jobs: 4,
		Dial: func(context.Context) (remote.Client, error) {
			once.Do(func() { close(dialled) })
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

func TestVerifyLineEndings(t *testing.T) {
	t.Parallel()
	text := "one\ntwo\nthree\n"
	crlf := strings.ReplaceAll(text, "\n", "\r\n")
	srv := remotetest.NewMem(map[string]string{
		"www/crlf.php": crlf, "www/lf.php": text, "www/mixed.php": "one\r\ntwo\nthree\r\n", "www/swap.php": "a\nb\r\n",
		"www/edit.php": "one\r\nTWO\r\nthree\r\n", "www/grown.php": text + "a whole new line that no line ending explains\n",
		"www/logo.bin": "\x00\r\n\r\n",
	})
	wants := []Want{want("crlf.php", text), want("lf.php", crlf), want("mixed.php", text), want("swap.php", "a\r\nb\n"),
		want("edit.php", text), want("grown.php", text), want("logo.bin", "\x00\n\n")}
	var downloads []string
	c := &remotetest.Faults{Client: srv, OnDownload: func(p string) error { downloads = append(downloads, p); return nil }}
	status := func(o VerifyOptions) (string, []Check) {
		t.Helper()
		downloads = nil
		checks, err := Verify(context.Background(), c, wants, o)
		if err != nil {
			t.Fatal(err)
		}
		var s []string
		for _, ch := range checks {
			s = append(s, ch.Status)
		}
		return strings.Join(s, " "), checks
	}
	got, checks := status(VerifyOptions{})
	if want := "line-endings line-endings line-endings line-endings differs differs differs"; got != want {
		t.Errorf("status %s\nwant   %s", got, want)
	}
	if ch := checks[0]; ch.LocalEOL != "LF" || ch.RemoteEOL != "CRLF" || ch.RemoteSize != int64(len(crlf)) {
		t.Errorf("crlf.php: %+v", ch)
	}
	if ch := checks[2]; ch.RemoteEOL != "mixed" {
		t.Errorf("mixed.php: %+v", ch)
	}
	// Neither a size no line ending explains nor a binary file is worth a download.
	if want := "www/crlf.php www/lf.php www/mixed.php www/swap.php www/edit.php"; strings.Join(downloads, " ") != want {
		t.Errorf("downloaded %v", downloads)
	}

	got, checks = status(VerifyOptions{Fast: true})
	if want := "differs differs differs ok differs differs differs"; got != want || len(downloads) != 0 {
		t.Errorf("fast: status %s, downloads %v", got, downloads)
	}
	for i, maybe := range []bool{true, true, true, false, true, false, false} {
		if checks[i].MaybeLineEndings != maybe {
			t.Errorf("fast: %s: maybe line endings %v", checks[i].Rel, !maybe)
		}
	}

	if got, _ = status(VerifyOptions{Exact: true}); strings.Contains(got, VerifyLineEndings) || strings.Join(downloads, " ") != "www/swap.php" {
		t.Errorf("exact: status %s, downloads %v", got, downloads)
	}
}

// A want without content (include files compared by size) stays a size comparison.
func TestVerifyWithoutContent(t *testing.T) {
	t.Parallel()
	srv := remotetest.NewMem(map[string]string{"www/a.js": "a\r\n"})
	checks, err := Verify(context.Background(), srv, []Want{{Rel: "a.js", Remote: "www/a.js", Size: 2}}, VerifyOptions{Fast: true})
	if err != nil || checks[0].Status != VerifyDiffers || checks[0].MaybeLineEndings {
		t.Errorf("%+v %v", checks, err)
	}
}
