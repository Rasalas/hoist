package agent

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/proctree"
)

// site is a project root served by PHP's built-in server: the script lies
// in public/, the remote root's .hoist/ next to it.
type site struct {
	root, web string
	base      string // http://127.0.0.1:port
	s         *Script
	c         *Client
}

const testLock = "0a1b2c3d4e5f6071"

// phpSite starts `php -S` on a copy of tree (testdata path or "") and
// uploads s like hoist would. It skips without a local php.
func phpSite(t *testing.T, s *Script, src string) *site {
	t.Helper()
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("no php on this machine; the integration tests cover the agent in Docker")
	}
	root := t.TempDir()
	if src != "" {
		if err := os.CopyFS(root, os.DirFS(src)); err != nil {
			t.Fatal(err)
		}
	}
	web := filepath.Join(root, "public")
	for _, d := range []string{web, filepath.Join(root, ".hoist")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeLock(t, root, testLock)
	if s.KeyInFile {
		put(t, root, meta.AgentFile("", s.ID, meta.AgentKey), s.KeyFile())
	}
	put(t, root, "public/"+s.Name(), s.Source())

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(php, "-n", "-d", "display_errors=0", "-S", addr, "-t", web)
	cmd.Env = append(os.Environ(), "PHP_CLI_SERVER_WORKERS=4")
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	cmd.WaitDelay = time.Second
	tree, err := proctree.Start(cmd, true) // the server's workers end with it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tree.Kill()
		_ = cmd.Wait()
		tree.Close()
		if t.Failed() {
			t.Logf("php -S:\n%s", log.String())
		}
	})
	for i := 0; ; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		if i > 100 {
			t.Fatalf("php -S did not start:\n%s", log.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	st := &site{root: root, web: web, base: "http://" + addr, s: s}
	st.c = &Client{HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		URL: st.base + "/" + s.Name(), Script: s, Grace: 2 * time.Second, Poll: 50 * time.Millisecond,
		ReadStatus: func(context.Context) ([]byte, error) {
			return os.ReadFile(filepath.Join(root, filepath.FromSlash(meta.AgentFile("", s.ID, meta.AgentStatus))))
		}}
	return st
}

func put(t *testing.T, root, rel string, b []byte) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeLock(t *testing.T, root, token string) {
	l := meta.Lock{Schema: 1, Token: token, Operation: "push", ExpiresAt: time.Now().Add(time.Hour)}
	put(t, root, ".hoist/"+meta.LockFile, l.Encode())
}

func (st *site) exists(rel string) bool {
	_, err := os.Stat(filepath.Join(st.root, filepath.FromSlash(strings.TrimPrefix(rel, "/"))))
	return err == nil
}

func (st *site) seqFile() string {
	b, _ := os.ReadFile(filepath.Join(st.root, filepath.FromSlash(meta.AgentFile("", st.s.ID, meta.AgentSeq))))
	return string(b)
}

func newScript(t *testing.T, keyInFile bool, actions ...Action) *Script {
	s, err := New(actions, testLock, 1, 1, keyInFile)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestProbeDescribesTheHost(t *testing.T) {
	for _, inFile := range []bool{false, true} {
		t.Run(fmt.Sprintf("key in file %v", inFile), func(t *testing.T) {
			s := newScript(t, inFile)
			c, err := ParseConfig(s.Source())
			if err != nil || inFile == (c.Key == hex.EncodeToString(s.Key)) || inFile != (c.Key == "") {
				t.Fatal("the key must be in the script exactly when it is not in a file")
			}
			st := phpSite(t, s, "")
			p, err := st.c.Probe(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if p.PHP == "" || p.SAPI != "cli-server" || p.Laravel || !strings.HasSuffix(p.Root, filepath.Base(st.root)) {
				t.Errorf("probe %+v", p)
			}
			if st.seqFile() != "1" {
				t.Errorf("seq file %q", st.seqFile())
			}
			if err := st.c.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			for _, p := range append(meta.AgentFiles("", s.ID), "public/"+s.Name()) {
				if st.exists(p) {
					t.Errorf("%s still there after shutdown", p)
				}
			}
		})
	}
}

// raw sends a hand-made request; sign false sends a wrong signature.
func (st *site) raw(t *testing.T, method string, seq int64, body []byte, sign bool) (int, string) {
	t.Helper()
	nonce := "00112233445566778899aabbccddeeff"
	req, _ := http.NewRequest(method, st.c.URL, bytes.NewReader(body))
	sig := Sign(st.s.Key, st.s.Name(), seq, nonce, body)
	if !sign {
		sig = Sign(make([]byte, 32), st.s.Name(), seq, nonce, body)
	}
	req.Header.Set(HeaderSeq, strconv.FormatInt(seq, 10))
	req.Header.Set(HeaderNonce, nonce)
	req.Header.Set(HeaderSignature, sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func body(t *testing.T, r Request) []byte {
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTheAgentRefusesEverythingButSignedFreshRequests(t *testing.T) {
	s := newScript(t, true, Action{Name: "mark", Kind: KindPHP, File: "mark.php"})
	st := phpSite(t, s, "")
	put(t, st.root, "mark.php", []byte("<?php return function (array $ctx) { file_put_contents(__DIR__ . '/marked', 'x'); echo \"marked\\n\"; return 0; };\n"))
	if _, err := st.c.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	zero := 0
	task := body(t, Request{Action: "task", Lock: testLock, Task: &zero})
	bare := func(name string, code int, out string) {
		t.Helper()
		if code != http.StatusNotFound || out != "" {
			t.Errorf("%s: %d %q, want a bare 404", name, code, out)
		}
		if st.exists("marked") {
			t.Fatalf("%s: the action ran", name)
		}
		if st.seqFile() != "1" {
			t.Errorf("%s: seq file changed to %q", name, st.seqFile())
		}
	}
	code, out := st.raw(t, http.MethodPost, 2, task, false)
	bare("bad signature", code, out)
	code, out = st.raw(t, http.MethodGet, 2, nil, true)
	bare("GET", code, out)
	code, out = st.raw(t, http.MethodPost, 2, body(t, Request{Action: "task", Task: &zero}), true)
	bare("no lock token", code, out)
	code, out = st.raw(t, http.MethodPost, 2, body(t, Request{Action: "task", Lock: "ffffffffffffffff", Task: &zero}), true)
	bare("another lock token", code, out)
	code, out = st.raw(t, http.MethodPost, 2, body(t, Request{Action: "eval", Lock: testLock}), true)
	bare("unknown action", code, out)
	one := 1
	code, out = st.raw(t, http.MethodPost, 2, body(t, Request{Action: "task", Lock: testLock, Task: &one}), true)
	bare("task out of range", code, out)
	code, out = st.raw(t, http.MethodPost, 1, task, true)
	bare("replayed sequence number", code, out)
	code, out = st.raw(t, http.MethodPost, 2, append(task, bytes.Repeat([]byte(" "), MaxBody)...), true)
	bare("oversized body", code, out)

	// The lock moved on to another run: the token in the request no longer counts.
	writeLock(t, st.root, "ffffffffffffffff")
	code, out = st.raw(t, http.MethodPost, 2, task, true)
	bare("lock taken over", code, out)
	writeLock(t, st.root, testLock)

	// A valid request runs the action once; the same request again is a replay.
	code, out = st.raw(t, http.MethodPost, 2, task, true)
	if code != 200 || !strings.Contains(out, `"marked"`) || !st.exists("marked") {
		t.Fatalf("valid request: %d %q", code, out)
	}
	os.Remove(filepath.Join(st.root, "marked"))
	code, out = st.raw(t, http.MethodPost, 2, task, true)
	if code != http.StatusNotFound || out != "" || st.exists("marked") {
		t.Errorf("replay: %d %q", code, out)
	}
}

func TestAnExpiredAgentRemovesItself(t *testing.T) {
	s := newScript(t, true)
	st := phpSite(t, s, "")
	if _, err := st.c.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-TTL - time.Minute)
	for _, p := range []string{"public/" + s.Name(), meta.AgentFile("", s.ID, meta.AgentSeq)} {
		if err := os.Chtimes(filepath.Join(st.root, filepath.FromSlash(strings.TrimPrefix(p, "/"))), old, old); err != nil {
			t.Fatal(err)
		}
	}
	code, out := st.raw(t, http.MethodPost, 2, body(t, Request{Action: "probe", Lock: testLock}), true)
	if code != http.StatusNotFound || out != "" {
		t.Errorf("expired: %d %q", code, out)
	}
	for _, p := range append(meta.AgentFiles("", s.ID), "public/"+s.Name()) {
		if st.exists(p) {
			t.Errorf("%s still there", p)
		}
	}
}

func TestPHPTasksStreamOutputAndExitCodes(t *testing.T) {
	s := newScript(t, false,
		Action{Name: "warm", Kind: KindPHP, File: "tasks/warm.php"},
		Action{Name: "fail", Kind: KindPHP, File: "tasks/fail.php"},
		Action{Name: "throw", Kind: KindPHP, File: "tasks/throw.php"},
		Action{Name: "fatal", Kind: KindPHP, File: "tasks/fatal.php"},
		Action{Name: "gone", Kind: KindPHP, File: "tasks/gone.php"},
		Action{Name: "opcache", Kind: KindOpcache})
	st := phpSite(t, s, "")
	put(t, st.root, "tasks/warm.php", []byte(`<?php
return function (array $ctx) {
    echo "warming ", $ctx['env']['HOIST_COMMIT'], "\n";
    echo "get=", count($_GET), " method=", isset($_SERVER['REQUEST_METHOD']) ? 'set' : 'unset', "\n";
    echo "root=", basename($ctx['root']), "\npartial";
    return 0;
};
`))
	put(t, st.root, "tasks/fail.php", []byte("<?php return function () { echo \"no cache\\n\"; return 3; };\n"))
	put(t, st.root, "tasks/throw.php", []byte("<?php return function () { throw new RuntimeException('cache dir missing'); };\n"))
	// Past max_execution_time PHP ends the request with a fatal error.
	put(t, st.root, "tasks/fatal.php", []byte("<?php return function () { echo \"before\\n\"; set_time_limit(1); for (;;) {} };\n"))
	ctx := context.Background()
	if _, err := st.c.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	run := func(i int) (Done, string, error) {
		var out bytes.Buffer
		d, err := st.c.Run(ctx, i, map[string]string{"HOIST_COMMIT": "4f9c2e1"}, &out)
		return d, out.String(), err
	}
	d, out, err := run(0)
	if err != nil || d.Code != 0 || out != "warming 4f9c2e1\nget=0 method=unset\nroot="+filepath.Base(st.root)+"\npartial\n" {
		t.Errorf("warm: %+v %v %q", d, err, out)
	}
	var stf Status
	raw, _ := st.c.ReadStatus(ctx)
	if json.Unmarshal(raw, &stf) != nil || stf.State != "done" || stf.Lines != 4 || stf.Tail[3] != "partial" {
		t.Errorf("status file %s", raw)
	}
	if d, out, err := run(1); err != nil || d.Code != 3 || out != "no cache\n" {
		t.Errorf("fail: %+v %v %q", d, err, out)
	}
	if d, _, err := run(2); err != nil || d.Code != 1 || !strings.Contains(d.Error, "RuntimeException: cache dir missing") {
		t.Errorf("throw: %+v %v", d, err)
	}
	if d, out, err := run(3); err != nil || d.Code != 255 || !strings.Contains(d.Error, "Maximum execution time") || out != "before\n" {
		t.Errorf("fatal: %+v %v %q", d, err, out)
	}
	if d, _, err := run(4); err != nil || d.Code != 1 || !strings.Contains(d.Error, "tasks/gone.php is not on the server") {
		t.Errorf("gone: %+v %v", d, err)
	}
	if d, _, err := run(5); err != nil || d.Code != 0 || d.Opcache == "" {
		t.Errorf("opcache: %+v %v", d, err)
	}
}

func TestArtisanRunsInProcessWithoutTheRequest(t *testing.T) {
	s := newScript(t, true,
		Action{Name: "laravel:migrate", Kind: KindArtisan, Argv: []string{"migrate", "--force"}},
		Action{Name: "boom", Kind: KindArtisan, Argv: []string{"throw"}})
	st := phpSite(t, s, "testdata/laravel")
	ctx := context.Background()
	p, err := st.c.Probe(ctx)
	if err != nil || !p.Laravel || !p.Artisan {
		t.Fatalf("probe %+v %v", p, err)
	}
	var out bytes.Buffer
	d, err := st.c.Run(ctx, 0, map[string]string{"HOIST_COMMIT": "4f9c2e1"}, &out)
	if err != nil || d.Code != 0 {
		t.Fatalf("%+v %v\n%s", d, err, out.String())
	}
	if want := "console=true commit=4f9c2e1\nrequest=00\nMigrated: 2026_12_01_000000_create_coupons_table\n"; out.String() != want {
		t.Errorf("output %q, want %q", out.String(), want)
	}
	if b, _ := os.ReadFile(filepath.Join(st.root, "migrated.txt")); string(b) != "migrate --force --no-interaction" {
		t.Errorf("argv %q", b)
	}
	if d, err := st.c.Run(ctx, 1, nil, nil); err != nil || d.Code != 1 || !strings.Contains(d.Error, "no database") {
		t.Errorf("throw: %+v %v", d, err)
	}
}

// brokenOff answers 502 to task requests at once, while the request still
// reaches the server, like a proxy that gave up waiting.
type brokenOff struct{ done chan struct{} }

func (b brokenOff) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(r.Body)
	r.Body.Close()
	fwd := r.Clone(context.WithoutCancel(r.Context()))
	fwd.Body = io.NopCloser(bytes.NewReader(raw))
	if !bytes.Contains(raw, []byte(`"task"`)) {
		return http.DefaultTransport.RoundTrip(fwd)
	}
	go func() {
		defer close(b.done)
		if resp, err := http.DefaultTransport.RoundTrip(fwd); err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	return &http.Response{StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway", Header: http.Header{"Content-Type": {"text/html"}},
		Body: io.NopCloser(strings.NewReader("<h1>Bad Gateway</h1>")), Request: r}, nil
}

func TestABrokenOffRequestEndsWithTheStatusFile(t *testing.T) {
	s := newScript(t, true, Action{Name: "slow", Kind: KindPHP, File: "slow.php"}, Action{Name: "slowfail", Kind: KindPHP, File: "slowfail.php"})
	st := phpSite(t, s, "")
	put(t, st.root, "slow.php", []byte("<?php return function () { echo \"one\\n\"; usleep(300000); echo \"two\\n\"; return 0; };\n"))
	put(t, st.root, "slowfail.php", []byte("<?php return function () { usleep(300000); echo \"broke\\n\"; return 2; };\n"))
	ctx := context.Background()
	if _, err := st.c.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{0, 2} {
		b := brokenOff{done: make(chan struct{})}
		st.c.HTTP = &http.Client{Transport: b}
		var out bytes.Buffer
		d, err := st.c.Run(ctx, i, nil, &out)
		<-b.done
		if err != nil || d.Code != want || !strings.Contains(out.String(), "502 Bad Gateway") || !strings.Contains(out.String(), "reading the result from the status file") {
			t.Errorf("task %d: %+v %v\n%s", i, d, err, out.String())
		}
	}
}

func TestABrokenOffRequestThatNeverStartedIsUnknown(t *testing.T) {
	s := newScript(t, true, Action{Name: "x", Kind: KindPHP, File: "x.php"})
	st := phpSite(t, s, "")
	ctx := context.Background()
	if _, err := st.c.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	st.c.HTTP = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection reset by peer")
	})}
	st.c.Grace = 200 * time.Millisecond
	_, err := st.c.Run(ctx, 0, nil, io.Discard)
	if !errors.Is(err, ErrUnknown) || !strings.Contains(err.Error(), "never showed up") {
		t.Errorf("%v", err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTheProbeRefusesPHPServedAsText(t *testing.T) {
	for _, inFile := range []bool{false, true} {
		s := newScript(t, inFile)
		src := s.Source()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Write(src)
		}))
		c := &Client{HTTP: srv.Client(), URL: srv.URL + "/" + s.Name(), Script: s}
		_, err := c.Probe(context.Background())
		var pe *ProbeError
		if !errors.As(err, &pe) || !strings.Contains(err.Error(), "PHP source") || strings.Contains(err.Error(), hex.EncodeToString(s.Key)) {
			t.Errorf("key in file %v: %v", inFile, err)
		}
		srv.Close()
	}
}

func TestTheProbeNamesOtherAnswers(t *testing.T) {
	s := newScript(t, true)
	for status, want := range map[int]string{301: "redirected", 404: "not found", 500: "PHP failed", 200: "not the agent's"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if status == 301 {
				w.Header().Set("Location", "https://www.example.invalid/")
			}
			w.WriteHeader(status)
			w.Write([]byte("<html>shop</html>"))
		}))
		c := &Client{HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, URL: srv.URL + "/x.php", Script: s}
		if _, err := c.Probe(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%d: %v", status, err)
		}
		srv.Close()
	}
}
