package task

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

func TestCatalogMatchesConfig(t *testing.T) {
	var names []string
	for _, b := range config.Builtins {
		names = append(names, b.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, BuiltinNames()) {
		t.Errorf("config.Builtins %v, task builtins %v", names, BuiltinNames())
	}
}

func target() *config.Target {
	return &config.Target{Name: "app", Protocol: config.SSH, PHP: "php8.3", OpcacheReset: "cachetool opcache:reset",
		Build: &config.Build{Tasks: []string{"composer:install", "assets"}},
		Tasks: &config.Hooks{BeforeSwitch: []string{"laravel:migrate"}, AfterSwitch: []string{"laravel:optimize", "opcache:reset", "notify"}}}
}

func TestResolve(t *testing.T) {
	defs := map[string]*config.Task{
		"assets": {Run: "npm ci", Where: "local", Timeout: "15m"},
		"notify": {Run: "curl x", OnFailure: "warn"},
	}
	tg := target()
	build, err := Resolve(tg, defs, config.HookBuild)
	if err != nil || len(build) != 2 || build[0].Command != "composer install --no-dev --no-interaction --prefer-dist --optimize-autoloader" ||
		!build[0].Local || build[1].Timeout != 15*time.Minute {
		t.Fatalf("build %+v %v", build, err)
	}
	before, _ := Resolve(tg, defs, config.HookBeforeSwitch)
	if len(before) != 1 || before[0].Command != "php8.3 artisan migrate --force" || !before[0].Destructive || before[0].Local {
		t.Errorf("before %+v", before)
	}
	after, _ := Resolve(tg, defs, config.HookAfterSwitch)
	if len(after) != 3 || after[1].Command != "cachetool opcache:reset" || !after[2].Warns() {
		t.Errorf("after %+v", after)
	}
	// Without after_rollback a rollback runs the cache tasks of after_switch.
	rb, _ := Resolve(tg, defs, config.HookAfterRollback)
	if len(rb) != 2 || rb[0].Name != "laravel:optimize" || rb[1].Name != "opcache:reset" || rb[0].Hook != config.HookAfterRollback {
		t.Errorf("after_rollback %+v", rb)
	}
	tg.Tasks.AfterRollback = []string{}
	if rb, _ := Resolve(tg, defs, config.HookAfterRollback); len(rb) != 0 {
		t.Errorf("explicit empty after_rollback ran %+v", rb)
	}
	tg.OpcacheReset = ""
	if _, err := Resolve(tg, defs, config.HookAfterSwitch); err == nil || !strings.Contains(err.Error(), "opcache_reset") {
		t.Errorf("opcache without command: %v", err)
	}
}

type fakeExec struct {
	out  string
	code int
	err  error
	wait bool
}

func (f fakeExec) Supports(Spec) error { return nil }
func (f fakeExec) Exec(ctx context.Context, s Spec, dir string, out io.Writer) (int, error) {
	io.WriteString(out, f.out)
	if f.wait {
		<-ctx.Done()
		return -1, ctx.Err()
	}
	return f.code, f.err
}

func TestRunnerRedactsAndKeepsTail(t *testing.T) {
	red := &Redactor{}
	red.Add("s3cret", "s3cret-long")
	var out strings.Builder
	for i := range 50 {
		out.WriteString("line " + string(rune('a'+i%26)) + "\n")
	}
	out.WriteString("token=s3cret-long and s3cret\rprogress 50%")
	var log bytes.Buffer
	var lines []string
	r := Runner{Executor: fakeExec{out: out.String(), code: 2}, Redactor: red, Log: &log, On: func(e Event) {
		if e.Line != "" {
			lines = append(lines, e.Line)
		}
	}}
	res := r.Run(context.Background(), Spec{Name: "x", Hook: "after_switch", Command: "x", Timeout: time.Minute}, 0, 1)
	if res.Status != Failed || res.ExitCode != 2 || len(res.Tail) != TailLines || res.Tail[TailLines-2] != "token=******** and ********" || res.Tail[TailLines-1] != "progress 50%" {
		t.Fatalf("result %+v", res)
	}
	if strings.Contains(log.String(), "s3cret") || strings.Contains(strings.Join(lines, "\n"), "s3cret") || len(lines) != 52 {
		t.Errorf("leaked or lost lines: %d\n%s", len(lines), log.String())
	}
	r.Executor = fakeExec{code: 1}
	if res := r.Run(context.Background(), Spec{Name: "w", Command: "x", OnFailure: "warn", Timeout: time.Minute}, 0, 1); res.Status != Warned {
		t.Errorf("warn task: %+v", res)
	}
	r.Executor = fakeExec{wait: true}
	if res := r.Run(context.Background(), Spec{Name: "slow", Command: "x", Timeout: 20 * time.Millisecond}, 0, 1); res.Status != Failed || !strings.Contains(res.Error, "timed out after 20ms") {
		t.Errorf("timeout: %+v", res)
	}
}

func TestRunAllStopsAtTheFirstFailure(t *testing.T) {
	calls := 0
	ex := execFunc(func(s Spec) (int, error) {
		calls++
		if s.Name == "b" {
			return 1, nil
		}
		return 0, nil
	})
	r := Runner{Executor: ex}
	specs := []Spec{{Name: "a", Command: "a", Timeout: time.Second}, {Name: "b", Command: "b", Timeout: time.Second}, {Name: "c", Command: "c", Timeout: time.Second}}
	res, failed := r.RunAll(context.Background(), specs)
	if !failed || calls != 2 || res[0].Status != Done || res[1].Status != Failed || res[2].Status != Skipped {
		t.Errorf("%v %+v", failed, res)
	}
}

type execFunc func(Spec) (int, error)

func (f execFunc) Supports(Spec) error { return nil }
func (f execFunc) Exec(_ context.Context, s Spec, _ string, _ io.Writer) (int, error) {
	return f(s)
}

func TestSSHExecutorKeepsSecretsOffTheCommandLine(t *testing.T) {
	mem := remotetest.NewShellMem(nil)
	var stdin string
	mem.Run = func(_ context.Context, cmd string, o remote.ExecOptions) (int, error) {
		b, _ := io.ReadAll(o.Stdin)
		stdin = string(b)
		io.WriteString(o.Stdout, "ok\n")
		return 0, nil
	}
	s := WithEnv([]Spec{{Name: "x", Command: "php artisan x", Timeout: time.Minute}}, map[string]string{"API_KEY": "s3cret's"})[0]
	var out bytes.Buffer
	code, err := SSHExecutor{C: mem}.Exec(context.Background(), s, "/srv/app/releases/r1", &out)
	if code != 0 || err != nil || out.String() != "ok\n" {
		t.Fatal(code, err, out.String())
	}
	if strings.Join(mem.Commands, "\n") != ScriptCommand {
		t.Errorf("commands %v", mem.Commands)
	}
	want := "export API_KEY='s3cret'\\''s'\ncd /srv/app/releases/r1 || exit 125\nexec sh -c 'php artisan x' </dev/null 2>&1\n"
	if stdin != want {
		t.Errorf("stdin %q", stdin)
	}
	if err := (SSHExecutor{}).Supports(Spec{Name: "b", Local: true}); err == nil {
		t.Error("ssh executor accepted a local task")
	}
}

func TestLocalExecutor(t *testing.T) {
	if _, err := Shell(); err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	r := Runner{Executor: LocalExecutor{BaseEnv: os.Environ()}, Dir: dir}
	s := WithEnv([]Spec{{Name: "x", Command: `printf '%s' "$GREETING" > out.txt; echo done; exit 3`, Local: true, Timeout: time.Minute}}, map[string]string{"GREETING": "hi"})[0]
	res := r.Run(context.Background(), s, 0, 1)
	b, _ := os.ReadFile(filepath.Join(dir, "out.txt"))
	if res.ExitCode != 3 || string(b) != "hi" || strings.Join(res.Tail, ",") != "done" {
		t.Errorf("%+v %q", res, b)
	}
}

// A cancelled task ends with everything it started, also a background
// child that holds its output open.
func TestLocalTaskCancelEndsTheWholeTree(t *testing.T) {
	if _, err := Shell(); err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	r := Runner{Executor: LocalExecutor{BaseEnv: os.Environ()}, Dir: dir}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for !isFile(filepath.Join(dir, "pid")) {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	start := time.Now()
	res := r.Run(ctx, Spec{Name: "sleep", Command: "sleep 30 & echo $! > pid; sleep 30", Local: true, Timeout: time.Minute}, 0, 1)
	// Under 5 seconds: no SIGKILL and no WaitDelay was needed.
	if res.Status != Failed || time.Since(start) > 4*time.Second {
		t.Errorf("cancel: %+v after %s", res, time.Since(start))
	}
	if runtime.GOOS != "windows" { // MSYS pids are not Windows pids
		b, _ := os.ReadFile(filepath.Join(dir, "pid"))
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		for deadline := time.Now().Add(2 * time.Second); pid > 0 && alive(pid) && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond) // the reaper may need a moment
		}
		if pid == 0 || alive(pid) {
			t.Errorf("background child %d still runs", pid)
		}
	}
}

func TestFindShell(t *testing.T) {
	root := filepath.Join("C:", "Program Files", "Git")
	files := map[string]bool{filepath.Join(root, "bin", "sh.exe"): true}
	exists := func(p string) bool { return files[p] }
	look := func(paths map[string]string) func(string) (string, error) {
		return func(name string) (string, error) {
			if p, ok := paths[name]; ok {
				return p, nil
			}
			return "", exec.ErrNotFound
		}
	}
	for _, c := range []struct {
		goos  string
		paths map[string]string
		want  string
	}{
		{"linux", map[string]string{"sh": "/bin/sh"}, "/bin/sh"},
		{"windows", map[string]string{"sh": `C:\tools\sh.exe`, "git": filepath.Join(root, "cmd", "git.exe")}, `C:\tools\sh.exe`},
		{"windows", map[string]string{"git": filepath.Join(root, "cmd", "git.exe")}, filepath.Join(root, "bin", "sh.exe")},
		{"windows", map[string]string{"git": filepath.Join(root, "mingw64", "bin", "git.exe")}, filepath.Join(root, "bin", "sh.exe")},
		{"windows", map[string]string{"git": filepath.Join(root, "bin", "git.exe")}, filepath.Join(root, "bin", "sh.exe")},
	} {
		got, err := findShell(c.goos, look(c.paths), exists)
		if err != nil || got != c.want {
			t.Errorf("%s %v: %q, %v; want %q", c.goos, c.paths, got, err, c.want)
		}
	}
	files = map[string]bool{filepath.Join(root, "usr", "bin", "sh.exe"): true}
	if got, _ := findShell("windows", look(map[string]string{"git": filepath.Join(root, "cmd", "git.exe")}), exists); got != filepath.Join(root, "usr", "bin", "sh.exe") {
		t.Errorf("usr/bin: %q", got)
	}
	if _, err := findShell("windows", look(nil), exists); err == nil || !strings.Contains(err.Error(), "Git for Windows") {
		t.Errorf("no sh, no git: %v", err)
	}
	if _, err := findShell("linux", look(nil), exists); err == nil {
		t.Error("no sh on Unix must fail")
	}
}
