package task

import (
	"fmt"
	"maps"
	"slices"

	"github.com/rasalas/hoist/internal/config"
)

// builtins are the commands of config.Builtins; a test keeps the two equal.
// local is set when the task runs in the build.
var builtins = map[string]func(t *config.Target, local bool) string{
	"composer:install": func(t *config.Target, local bool) string {
		bin := "composer"
		if !local && t.Composer != "" {
			bin = t.Composer
		}
		return bin + " install --no-dev --no-interaction --prefer-dist --optimize-autoloader"
	},
	"laravel:migrate":       artisan("migrate --force"),
	"laravel:optimize":      artisan("optimize"),
	"laravel:cache:clear":   artisan("optimize:clear"),
	"laravel:storage:link":  artisan("storage:link --relative"),
	"laravel:queue:restart": artisan("queue:restart"),
	// The CLI's opcache_reset() does not reach PHP-FPM: the target names a command, or
	// hoist requests a single-use script through url (ADR 042).
	"opcache:reset": func(t *config.Target, _ bool) string { return t.OpcacheReset },
	// hoist probes the site itself.
	"doctor": func(*config.Target, bool) string { return "" },
}

func artisan(args string) func(*config.Target, bool) string {
	return func(t *config.Target, _ bool) string {
		php := t.PHP
		if php == "" {
			php = "php"
		}
		return php + " artisan " + args
	}
}

// cacheTasks are the built-ins after_rollback runs by default, when they
// are part of after_switch: they rebuild caches and change no data.
var cacheTasks = []string{"laravel:optimize", "laravel:cache:clear", "laravel:queue:restart", "opcache:reset"}

// BuiltinNames lists the built-in tasks this package implements, sorted.
func BuiltinNames() []string { return slices.Sorted(maps.Keys(builtins)) }

// HookNames are the tasks a hook of t runs. Without after_rollback, a
// rollback runs the cache tasks of after_switch.
func HookNames(t *config.Target, hook string) []string {
	switch hook {
	case config.HookBuild:
		if t.Build != nil {
			return t.Build.Tasks
		}
	case config.HookBeforeSwitch, config.HookAfterSwitch, config.HookAfterRollback:
		h := t.Tasks
		if h == nil {
			return nil
		}
		switch hook {
		case config.HookBeforeSwitch:
			return h.BeforeSwitch
		case config.HookAfterSwitch:
			return h.AfterSwitch
		}
		if h.AfterRollback != nil {
			return h.AfterRollback
		}
		var out []string
		for _, n := range h.AfterSwitch {
			if slices.Contains(cacheTasks, n) {
				out = append(out, n)
			}
		}
		return out
	}
	return nil
}

// Resolve turns the tasks of a hook into specs.
func Resolve(t *config.Target, defs map[string]*config.Task, hook string) ([]Spec, error) {
	var out []Spec
	for _, name := range HookNames(t, hook) {
		s, err := resolve(t, defs, hook, name)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// HookRun names the tasks hoist task run starts outside a deploy.
const HookRun = "run"

// ResolveRun resolves one task for hoist task run on the server.
func ResolveRun(t *config.Target, defs map[string]*config.Task, name string) (Spec, error) {
	s, err := resolve(t, defs, HookRun, name)
	if err != nil {
		return Spec{}, err
	}
	if s.Local {
		return Spec{}, fmt.Errorf("task %s runs on this machine (where = \"local\"); hoist task run runs tasks on the server", name)
	}
	// Run on its own, a failure always counts (exit 4).
	s.OnFailure = config.OnFailureFail
	return s, nil
}

func resolve(t *config.Target, defs map[string]*config.Task, hook, name string) (Spec, error) {
	s := Spec{Name: name, Hook: hook, Timeout: config.DefaultTaskTimeout, OnFailure: config.OnFailureFail, Local: hook == config.HookBuild}
	if b, ok := config.BuiltinTask(name); ok {
		cmd, ok := builtins[name]
		if !ok {
			return s, fmt.Errorf("built-in task %s is not implemented", name)
		}
		s.Builtin, s.Destructive, s.Command = true, b.Destructive, cmd(t, s.Local)
		if name == "opcache:reset" && s.Command == "" && t.SiteURL == "" {
			return s, fmt.Errorf("%s runs opcache:reset, which needs opcache_reset (a command that resets PHP-FPM, e.g. \"cachetool opcache:reset\") or url (hoist then requests a single-use script in the web root)", hook)
		}
		if name == "doctor" && t.SiteURL == "" {
			return s, fmt.Errorf("%s runs doctor, which needs url", hook)
		}
		return s, nil
	}
	k, ok := defs[name]
	if !ok || k == nil {
		return s, fmt.Errorf("%s runs %q, which is neither a built-in task nor defined under [tasks.%s]", hook, name, name)
	}
	s.Command, s.Timeout, s.Destructive, s.Local = k.Run, k.TimeoutDuration(), k.Destructive, k.RunsLocal()
	if k.OnFailure != "" {
		s.OnFailure = k.OnFailure
	}
	return s, nil
}

// WithEnv returns specs with env added to each.
func WithEnv(specs []Spec, env map[string]string) []Spec {
	out := make([]Spec, len(specs))
	for i, s := range specs {
		m := maps.Clone(s.Env)
		if m == nil {
			m = map[string]string{}
		}
		maps.Copy(m, env)
		s.Env = m
		s.EnvNames = slices.Sorted(maps.Keys(m))
		out[i] = s
	}
	return out
}
