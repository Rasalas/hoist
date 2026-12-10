package config

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Hooks a task can run in.
const (
	HookBuild         = "build"
	HookBeforeSwitch  = "before_switch"
	HookAfterSwitch   = "after_switch"
	HookAfterRollback = "after_rollback"
)

// Where a task runs.
const (
	WhereRemote = "remote"
	WhereLocal  = "local"
)

// Failure policies.
const (
	OnFailureFail = "fail"
	OnFailureWarn = "warn"
)

// DefaultTaskTimeout limits a task without timeout.
const DefaultTaskTimeout = 10 * time.Minute

// Builtin describes a task hoist ships; internal/task implements it.
type Builtin struct {
	Name        string
	Local       bool // may run in the build hook
	Remote      bool // may run on the server
	Destructive bool
}

// Builtins are the tasks hooks can name without defining them.
var Builtins = []Builtin{
	{Name: "composer:install", Local: true, Remote: true},
	{Name: "laravel:migrate", Remote: true, Destructive: true},
	{Name: "laravel:optimize", Remote: true},
	{Name: "laravel:cache:clear", Remote: true},
	{Name: "laravel:storage:link", Remote: true},
	{Name: "laravel:queue:restart", Remote: true},
	{Name: "opcache:reset", Remote: true},
	{Name: "doctor", Remote: true},
}

// BuiltinTask finds a built-in task by name.
func BuiltinTask(name string) (Builtin, bool) {
	for _, b := range Builtins {
		if b.Name == name {
			return b, true
		}
	}
	return Builtin{}, false
}

var taskNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// TimeoutDuration is the task's timeout, or the default.
func (k *Task) TimeoutDuration() time.Duration {
	if k.Timeout == "" {
		return DefaultTaskTimeout
	}
	d, _ := time.ParseDuration(k.Timeout)
	return d
}

// RunsLocal reports whether the task runs on this machine.
func (k *Task) RunsLocal() bool { return k.Where == WhereLocal }

func (k *Task) validate(name string) error {
	if !taskNameRE.MatchString(name) {
		if strings.Contains(name, ":") {
			return fmt.Errorf("task %q: names with ':' are reserved for built-in tasks", name)
		}
		return fmt.Errorf("task %q: use letters, digits, '.', '_' and '-'", name)
	}
	if strings.TrimSpace(k.Run) == "" {
		return fmt.Errorf("task %q: run is required", name)
	}
	switch k.Where {
	case "", WhereRemote, WhereLocal:
	default:
		return fmt.Errorf("task %q: unknown where %q (want remote or local)", name, k.Where)
	}
	if k.Timeout != "" {
		if d, err := time.ParseDuration(k.Timeout); err != nil || d <= 0 {
			return fmt.Errorf("task %q: timeout %q is not a duration like 90s or 15m", name, k.Timeout)
		}
	}
	switch k.OnFailure {
	case "", OnFailureFail, OnFailureWarn:
	default:
		return fmt.Errorf("task %q: unknown on_failure %q (want fail or warn)", name, k.OnFailure)
	}
	return nil
}

// HookList is one hook and the task names it runs, in order.
type HookList struct {
	Hook  string
	Tasks []string
}

// HookTasks lists a target's hooks with the task names each runs.
func (t *Target) HookTasks() []HookList {
	var out []HookList
	if t.Build != nil {
		out = append(out, HookList{HookBuild, t.Build.Tasks})
	}
	if h := t.Tasks; h != nil {
		out = append(out, HookList{HookBeforeSwitch, h.BeforeSwitch}, HookList{HookAfterSwitch, h.AfterSwitch}, HookList{HookAfterRollback, h.AfterRollback})
	}
	return out
}

// validateTasks checks [tasks.<name>] and every name a target's hooks use.
func validateTasks(f *File) error {
	names := make([]string, 0, len(f.Tasks))
	for n := range f.Tasks {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		k := f.Tasks[n]
		if k == nil {
			return fmt.Errorf("task %q is empty", n)
		}
		if _, ok := BuiltinTask(n); ok {
			return fmt.Errorf("task %q: a built-in task has that name", n)
		}
		if err := k.validate(n); err != nil {
			return err
		}
	}
	for _, t := range f.Targets {
		if err := t.checkHooks(f.Tasks); err != nil {
			return fmt.Errorf("target %q: %w", t.Name, err)
		}
	}
	return nil
}

func (t *Target) checkHooks(tasks map[string]*Task) error {
	for _, hl := range t.HookTasks() {
		hook := hl.Hook
		seen := map[string]bool{}
		for _, name := range hl.Tasks {
			if seen[name] {
				return fmt.Errorf("%s runs task %q twice", hook, name)
			}
			seen[name] = true
			if err := t.checkHookTask(hook, name, tasks); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *Target) checkHookTask(hook, name string, tasks map[string]*Task) error {
	if b, ok := BuiltinTask(name); ok {
		switch {
		case hook == HookBuild && !b.Local:
			return fmt.Errorf("build cannot run %s: it needs the server", name)
		case hook != HookBuild && !b.Remote:
			return fmt.Errorf("%s cannot run %s on the server", hook, name)
		case hook == HookBeforeSwitch && !t.IsReleases():
			// In place, the new files are still under temp names before the swap.
			return fmt.Errorf("before_switch cannot run %s on a filephase target: the new files are not in place yet; put it in after_switch", name)
		case name == "opcache:reset" && t.OpcacheReset == "":
			// The fallback through url (a single-use script in the web root) is not built yet.
			return fmt.Errorf("%s runs opcache:reset, which needs opcache_reset (a command that resets PHP-FPM, e.g. \"cachetool opcache:reset\")", hook)
		case name == "doctor" && t.SiteURL == "":
			return fmt.Errorf("%s runs doctor, which needs url", hook)
		}
		return nil
	}
	k, ok := tasks[name]
	if !ok {
		return fmt.Errorf("%s runs %q, which is neither a built-in task nor defined under [tasks.%s]", hook, name, name)
	}
	if hook == HookBuild && !k.RunsLocal() {
		return fmt.Errorf("build runs task %q, which runs on the server; set where = \"local\" on [tasks.%s]", name, name)
	}
	if k.OnFailure == OnFailureWarn && (hook == HookBuild || hook == HookBeforeSwitch) {
		return fmt.Errorf("%s runs task %q with on_failure = \"warn\"; only after_switch and after_rollback can go on after a failure", hook, name)
	}
	return nil
}
