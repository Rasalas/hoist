//go:build integration

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/agent"
	"github.com/rasalas/hoist/internal/remote/testservers"
)

// liveAgentProject deploys to s's www folder, which web serves; the target
// runs its tasks through the PHP agent (ADR 052). The config's tasks come
// from tasks and can be rewritten with the returned function.
func liveAgentProject(t *testing.T, s testservers.Server, web testservers.Web, laravel bool, tasks string) (dir, root string, setTasks func(string)) {
	t.Helper()
	dir, root = t.TempDir(), testservers.Root(t)
	if laravel {
		testservers.PHP.Laravel(t, root)
	}
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "public/coupons.txt", "v1")
	write(t, dir, "database/migrations/2026_12_11_000000_create_coupons_table.php", `<?php
use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

class CreateCouponsTable extends Migration
{
    public function up()
    {
        Schema::create('coupons', function (Blueprint $table) {
            $table->id();
            $table->string('code')->unique();
        });
    }
}
`)
	write(t, dir, "deploy/warm.php", "<?php return function (array $ctx) { echo \"warmed \", basename($ctx['root']), \" for \", $ctx['env']['HOIST_TARGET'], \"\\n\"; return 0; };\n")
	write(t, dir, "deploy/fail.php", "<?php return function () { echo \"no coupons cache\\n\"; return 3; };\n")
	write(t, dir, "deploy/slow.php", "<?php return function () { for ($i = 1; $i <= 3; $i++) { echo \"batch $i\\n\"; sleep(1); } return is_file(__DIR__ . '/slow.fail') ? 3 : 0; };\n")
	write(t, dir, "deploy/spin.php", "<?php return function () { echo \"spinning\\n\"; $t = microtime(true); while (microtime(true) - $t < 30) { } return 0; };\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "base")
	cfg := fmt.Sprintf("[targets.it]\nprotocol = %q\nhost = \"localhost\"\nport = %d\nuser = %q\nremote_root = %q\npassword = \"env:HOIST_IT_PASSWORD\"\nenv = \"staging\"\n"+
		"public_dir = \"public\"\nurl = %q\n", s.Protocol, s.Port, testservers.User, root, web.URL(root)+"/public/")
	if s.Protocol == "ftps" {
		cfg += "tls_verify = false\n"
	}
	cfg += "[tasks.warm]\nphp = \"deploy/warm.php\"\n[tasks.fail]\nphp = \"deploy/fail.php\"\n[tasks.slow]\nphp = \"deploy/slow.php\"\n[tasks.spin]\nphp = \"deploy/spin.php\"\n" +
		"[tasks.status]\nartisan = \"migrate:status\"\n[tasks.prune]\nartisan = \"coupons:prune --days=30\"\n"
	setTasks = func(tasks string) { write(t, dir, ".hoist/config.toml", cfg+"[targets.it.tasks]\n"+tasks) }
	setTasks(tasks)
	setenv(t, "HOIST_IT_PASSWORD", testservers.Password)
	setenv(t, "SSH_AUTH_SOCK", "")
	return dir, root, setTasks
}

// noLiveAgentLeft fails when a script or file of the agent is still on the server.
func noLiveAgentLeft(t *testing.T, c *liveConn) {
	t.Helper()
	for _, d := range []string{"/public", "/.hoist"} {
		es, err := c.List(context.Background(), c.root+d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range es {
			if strings.HasPrefix(e.Name, "hoist-agent-") {
				t.Errorf("left on the server: %s%s/%s", c.root, d, e.Name)
			}
		}
	}
}

func expectRun(t *testing.T, dir string, want int, args ...string) string {
	t.Helper()
	out, errOut, code := run(t, dir, append(args, "--trust-host-key")...)
	if code != want {
		t.Fatalf("%v: exit %d, want %d\nstdout:\n%s\nstderr:\n%s", args, code, want, out, errOut)
	}
	return out + errOut
}

func contains(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
}

func TestLiveAgentRunsLaravelTasks(t *testing.T) {
	for _, s := range testservers.SharesWeb {
		t.Run(s.Name, func(t *testing.T) {
			dir, root, setTasks := liveAgentProject(t, s, testservers.PHP, true, "after_switch = [\"laravel:migrate\", \"warm\", \"opcache:reset\"]\n")
			c := liveClient(t, s, root)

			out := expectRun(t, dir, 0, "push", "--yes", "--all")
			contains(t, out, "runs a temporary PHP script on the server", "Migrated:", "2026_12_11_000000_create_coupons_table",
				"warmed "+strings.TrimPrefix(root, "www/")+" for it", "OPcache reset through")
			if c.get(t, "public/coupons.txt") != "v1" {
				t.Error("coupons.txt not deployed")
			}
			noLiveAgentLeft(t, c)

			out = expectRun(t, dir, 0, "task", "run", "status", "--yes")
			contains(t, out, "Yes", "2026_12_11_000000_create_coupons_table")
			out = expectRun(t, dir, exitInconsistent, "task", "run", "prune", "--yes")
			contains(t, out, `There are no commands defined in the "coupons" namespace.`)

			// A failing task after the switch: the files stay live, exit 4.
			setTasks("after_switch = [\"fail\", \"warm\"]\n")
			commitChange(t, dir, "public/coupons.txt", "v2")
			out = expectRun(t, dir, exitInconsistent, "push", "--yes", "--since", "remote")
			contains(t, out, "no coupons cache", "exit status 3")
			if c.get(t, "public/coupons.txt") != "v2" {
				t.Error("the files should stay live")
			}
			noLiveAgentLeft(t, c)
		})
	}
}

// gatewayTimeout answers every task request with 504 after a moment, like
// a proxy that gives up, while the request goes on to PHP.
type gatewayTimeout struct{ done chan struct{} }

func (g *gatewayTimeout) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if !bytes.Contains(body, []byte(`"action":"task"`)) {
		return http.DefaultTransport.RoundTrip(r)
	}
	go func() {
		defer close(g.done)
		r := r.Clone(context.Background())
		r.Body = io.NopCloser(bytes.NewReader(body))
		if resp, err := http.DefaultTransport.RoundTrip(r); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	time.Sleep(300 * time.Millisecond)
	return &http.Response{StatusCode: http.StatusGatewayTimeout, Status: "504 Gateway Timeout", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader("<h1>504 Gateway Time-out</h1>")), Request: r}, nil
}

func TestLiveAgentRecoversABrokenOffRequestFromTheStatusFile(t *testing.T) {
	s := testservers.SharesWeb[0]
	dir, root, _ := liveAgentProject(t, s, testservers.PHP, false, "")
	c := liveClient(t, s, root)
	expectRun(t, dir, 0, "push", "--yes", "--all")
	for _, want := range []int{0, exitInconsistent} {
		if want != 0 {
			if err := c.Upload(context.Background(), strings.NewReader("x"), root+"/deploy/slow.fail"); err != nil {
				t.Fatal(err)
			}
		}
		g := &gatewayTimeout{done: make(chan struct{})}
		testRuntime(t).HTTP = &http.Client{Transport: g}
		out := expectRun(t, dir, want, "task", "run", "slow", "--yes")
		contains(t, out, "504 Gateway Timeout", "status file", "batch 1", "batch 3")
		if strings.Contains(out, "504 Gateway Time-out") {
			t.Error("the proxy's page should not be shown as task output")
		}
		<-g.done
	}
	noLiveAgentLeft(t, c)
}

func TestLiveAgentOnRestrictedPHP(t *testing.T) {
	s := testservers.SharesWeb[1]
	dir, root, _ := liveAgentProject(t, s, testservers.PHPRestricted, false, "")
	c := liveClient(t, s, root)
	expectRun(t, dir, 0, "push", "--yes", "--all")

	out := expectRun(t, dir, 0, "task", "run", "warm", "--yes")
	contains(t, out, "warmed "+strings.TrimPrefix(root, "www/"))
	out = expectRun(t, dir, exitInconsistent, "task", "run", "opcache:reset", "--yes")
	contains(t, out, "opcache_reset() was refused")
	out = expectRun(t, dir, exitInconsistent, "task", "run", "spin", "--yes")
	contains(t, out, "spinning", "Maximum execution time")
	noLiveAgentLeft(t, c)
}

func TestLiveAgentServedAsTextIsRefusedAtTheProbe(t *testing.T) {
	s := testservers.SharesWeb[0]
	dir, root, _ := liveAgentProject(t, s, testservers.PHPText, false, "after_switch = [\"warm\"]\n")
	c := liveClient(t, s, root)
	out := expectRun(t, dir, exitFailure, "push", "--yes", "--all")
	contains(t, out, "PHP source", "public_dir")
	if strings.Contains(out, "warmed") {
		t.Error("no task may run")
	}
	if _, err := c.Stat(context.Background(), root+"/public/coupons.txt"); err == nil {
		t.Error("the server should be unchanged")
	}
	noLiveAgentLeft(t, c)
}

func TestLiveLeftoverAgentFoundByDoctorAndRemovedByClean(t *testing.T) {
	s := testservers.SharesWeb[1]
	dir, root, _ := liveAgentProject(t, s, testservers.PHP, false, "")
	c := liveClient(t, s, root)
	expectRun(t, dir, 0, "push", "--yes", "--all")

	// What a killed run leaves: the script in the web root, its key in .hoist/.
	// The run's lock is gone, so the script answers nothing, signed or not.
	sc, err := agent.New([]agent.Action{{Name: "warm", Kind: agent.KindPHP, File: "deploy/warm.php"}}, "0a1b2c3d4e5f6071", 1, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for p, body := range map[string][]byte{"/public/" + sc.Name(): sc.Source(), "/.hoist/hoist-agent-" + sc.ID + ".key": sc.KeyFile()} {
		if err := c.Upload(ctx, bytes.NewReader(body), root+p); err != nil {
			t.Fatal(err)
		}
	}
	url := testservers.PHP.URL(root) + "/public/" + sc.Name()
	task := 0
	req, _ := json.Marshal(agent.Request{Action: "task", Lock: "0a1b2c3d4e5f6071", Task: &task})
	for name, r := range map[string]func() *http.Request{
		"get": func() *http.Request { r, _ := http.NewRequest("GET", url, nil); return r },
		"unsigned": func() *http.Request {
			r, _ := http.NewRequest("POST", url, bytes.NewReader(req))
			return r
		},
		"wrong key": func() *http.Request { return signed(url, sc.Name(), make([]byte, 32), req) },
		"no lock":   func() *http.Request { return signed(url, sc.Name(), sc.Key, req) },
	} {
		resp, err := http.DefaultClient.Do(r())
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || len(b) != 0 {
			t.Errorf("%s: %d %q, want a bare 404", name, resp.StatusCode, b)
		}
	}
	if resp, err := http.Get(testservers.PHP.URL(root) + "/.hoist/hoist-agent-" + sc.ID + ".key"); err != nil || resp.StatusCode == http.StatusOK {
		t.Errorf("the key is readable over HTTP: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	if _, err := c.Stat(ctx, root+"/.hoist/hoist-agent-"+sc.ID+".seq"); err == nil {
		t.Error("a refused request must not advance the sequence")
	}

	// The control: with the run's lock back, the same signed request runs once.
	lock := root + "/.hoist/lock.json"
	if err := c.Upload(ctx, strings.NewReader(`{"schema":1,"token":"0a1b2c3d4e5f6071","operation":"push","acquired_at":"2026-12-11T09:00:00Z","expires_at":"2026-12-11T09:05:00Z"}`), lock); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{http.StatusOK, http.StatusNotFound} {
		resp, err := http.DefaultClient.Do(signed(url, sc.Name(), sc.Key, req))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want || (i == 0) != strings.Contains(string(b), "warmed") {
			t.Errorf("request %d: %d %q", i, resp.StatusCode, b)
		}
	}
	if err := c.Remove(ctx, lock); err != nil {
		t.Fatal(err)
	}

	out := expectRun(t, dir, exitDrift, "doctor")
	contains(t, out, sc.Name(), "hoist clean removes it")
	out = expectRun(t, dir, 0, "clean", "--yes")
	contains(t, out, "Removed 4 leftover files")
	noLiveAgentLeft(t, c)
}

func signed(url, name string, key, body []byte) *http.Request {
	r, _ := http.NewRequest("POST", url, bytes.NewReader(body))
	nonce := "00112233445566778899aabbccddeeff"
	r.Header.Set(agent.HeaderSeq, "1")
	r.Header.Set(agent.HeaderNonce, nonce)
	r.Header.Set(agent.HeaderSignature, agent.Sign(key, name, 1, nonce, body))
	return r
}
