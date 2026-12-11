package cmd

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

// textProject is a project whose base and HEAD differ in one line of
// shop.php; the server holds what an editor uploaded: the base with CRLF.
func textProject(t *testing.T) (string, *remotetest.Mem) {
	t.Helper()
	dir := project(t, "staging")
	git(t, dir, "config", "core.autocrlf", "false")
	write(t, dir, "shop.php", shopBase)
	write(t, dir, "lib/vat.php", vat)
	git(t, dir, "add", "shop.php", "lib/vat.php")
	git(t, dir, "commit", "-qm", "shop")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	write(t, dir, "shop.php", shopNew)
	git(t, dir, "commit", "-qam", "coupons")
	mem := fakeServer(t, map[string]string{"/www/index.php": "v2", "/www/shop.php": crlf(shopBase), "/www/lib/vat.php": crlf(vat)})
	return dir, mem
}

const (
	shopBase = "<?php\n$vat = 19;\n$coupons = false;\n\nfunction total($cart) {\n    return array_sum($cart);\n}\n"
	shopNew  = "<?php\n$vat = 19;\n$coupons = true;\n\nfunction total($cart) {\n    return array_sum($cart);\n}\n"
	vat      = "<?php\nreturn 19;\n"
)

type verifyDoc struct {
	Result      string
	ExitCode    int `json:"exit_code"`
	Checked     int
	Problems    []verifyDocFile
	LineEndings []verifyDocFile `json:"line_endings"`
}

type verifyDocFile struct {
	Path, Status string
	Local        string `json:"local_eol"`
	Remote       string `json:"remote_eol"`
	Maybe        bool   `json:"maybe_line_endings"`
}

func verifyJSONOf(t *testing.T, dir string, wantCode int, args ...string) verifyDoc {
	t.Helper()
	out, errOut, code := run(t, dir, append(append([]string{"verify"}, args...), "--json")...)
	var doc verifyDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != wantCode || doc.ExitCode != wantCode {
		t.Fatalf("code %d, want %d: %v\n%s\n%s", code, wantCode, err, out, errOut)
	}
	return doc
}

func TestVerifyOtherLineEndingsAreNoMismatch(t *testing.T) {
	t.Parallel()
	dir, mem := textProject(t)
	mem.Put("/www/shop.php", crlf(shopNew))
	out, errOut, code := run(t, dir, "verify")
	for _, want := range []string{"All 3 files match; 2 of them with other line endings", "only the line endings differ  lib/vat.php  (local LF, server CRLF)"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("code %d, no %q in:\n%s\n%s", code, want, out, errOut)
		}
	}
	doc := verifyJSONOf(t, dir, 0)
	if doc.Result != "match" || doc.Checked != 3 || len(doc.Problems) != 0 || len(doc.LineEndings) != 2 ||
		doc.LineEndings[0] != (verifyDocFile{Path: "lib/vat.php", Status: "line-endings", Local: "LF", Remote: "CRLF"}) {
		t.Errorf("%+v", doc)
	}

	// A real edit still fails, and is not hidden by its line endings.
	mem.Put("/www/shop.php", crlf(shopNew)+"// hotfix\r\n")
	doc = verifyJSONOf(t, dir, exitDrift)
	if doc.Result != "mismatch" || len(doc.Problems) != 1 || doc.Problems[0].Path != "shop.php" || doc.Problems[0].Status != "differs" || len(doc.LineEndings) != 1 {
		t.Errorf("%+v", doc)
	}
	if out, _, _ := run(t, dir, "verify"); !strings.Contains(out, "1 of 3 files do not match") || !strings.Contains(out, "1 with other line endings") {
		t.Errorf("%s", out)
	}

	// --fast reads no content, so it says what the size allows and no more.
	mem.Put("/www/shop.php", crlf(shopNew))
	doc = verifyJSONOf(t, dir, exitDrift, "--fast")
	if len(doc.LineEndings) != 0 || len(doc.Problems) != 2 || !doc.Problems[0].Maybe || doc.Problems[0].Status != "differs" {
		t.Errorf("%+v", doc)
	}
	if out, _, _ := run(t, dir, "verify", "--fast"); !strings.Contains(out, "different size, maybe only line endings  lib/vat.php") || !strings.Contains(out, "--fast downloads nothing") {
		t.Errorf("%s", out)
	}
}

func TestVerifyListsFewOfManyLineEndings(t *testing.T) {
	t.Parallel()
	dir := project(t, "staging")
	files := map[string]string{"/www/index.php": "v2"}
	for i := range 30 {
		name := fmt.Sprintf("views/page%02d.php", i)
		write(t, dir, name, "<h1>\nPage\n")
		files["/www/"+name] = "<h1>\r\nPage\r\n"
	}
	git(t, dir, "config", "core.autocrlf", "false")
	git(t, dir, "add", "views")
	git(t, dir, "commit", "-qm", "views")
	fakeServer(t, files)
	out, _, code := run(t, dir, "verify")
	if code != 0 || strings.Count(out, "only the line endings differ") != 5 || !strings.Contains(out, "and 25 more that differ only in line endings (--json lists all)") {
		t.Errorf("code %d\n%s", code, out)
	}
	if doc := verifyJSONOf(t, dir, 0); len(doc.LineEndings) != 30 {
		t.Errorf("%d in --json", len(doc.LineEndings))
	}
}

func TestMarkAcceptsOtherLineEndings(t *testing.T) {
	t.Parallel()
	dir, mem := textProject(t)
	mem.Put("/www/shop.php", crlf(shopNew))
	out, errOut, code := run(t, dir, "mark", "--yes")
	if code != 0 || !strings.Contains(out, "2 of them with other line endings") || !strings.Contains(mustGet(t, mem, "/www/.hoist/deployed.json"), `"mark": "verified"`) {
		t.Errorf("code %d\n%s\n%s", code, out, errOut)
	}
}

func TestReleaseVerifyOtherLineEndings(t *testing.T) {
	t.Parallel()
	dir := sshProject(t, "")
	git(t, dir, "config", "core.autocrlf", "false")
	commitChange(t, dir, "shop.php", shopNew)
	commitChange(t, dir, "lib/vat.php", vat)
	mem, _ := releaseServer(t, nil)
	if out, errOut, code := run(t, dir, "push", "--yes"); code != 0 {
		t.Fatalf("push %d\n%s\n%s", code, out, errOut)
	}
	live := "/www/releases/" + currentRelease(t, mem) + "/"
	mem.Put(live+"shop.php", crlf(shopNew))
	doc := verifyJSONOf(t, dir, 0)
	if len(doc.Problems) != 0 || len(doc.LineEndings) != 1 || doc.LineEndings[0] != (verifyDocFile{Path: "shop.php", Status: "line-endings", Local: "LF", Remote: "CRLF"}) {
		t.Errorf("%+v", doc)
	}
	mem.Put(live+"lib/vat.php", "<?php\r\nreturn 7;\r\n")
	doc = verifyJSONOf(t, dir, exitDrift)
	if len(doc.Problems) != 1 || doc.Problems[0].Path != "lib/vat.php" || doc.Problems[0].Status != "differs" || len(doc.LineEndings) != 1 {
		t.Errorf("%+v", doc)
	}
	doc = verifyJSONOf(t, dir, exitDrift, "--fast")
	if len(doc.Problems) != 2 || len(doc.LineEndings) != 0 || !doc.Problems[0].Maybe || !doc.Problems[1].Maybe {
		t.Errorf("--fast: %+v", doc)
	}
}
