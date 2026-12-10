package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/task"
)

// Helpers for the commands besides push and rollback on release targets (ADR 044).

// liveRelease reads the release current points at, its record and the release folders.
func liveRelease(ctx context.Context, c remote.Client, t *config.Target) (*deploy.ReleaseState, error) {
	cur, ids, err := deploy.ReadLive(ctx, c, t.MetaRoot())
	if err != nil {
		return nil, err
	}
	rs := &deploy.ReleaseState{Current: cur, Releases: ids}
	if cur != "" {
		if rec, _, err := (meta.Store{C: c, Root: t.MetaRoot()}).ReadRelease(ctx, cur); err == nil {
			rs.Record = rec
		}
	}
	return rs, nil
}

// needLive reads the live release and refuses a target without one.
func needLive(ctx context.Context, c remote.Client, t *config.Target, command string) (*deploy.ReleaseState, error) {
	rs, err := liveRelease(ctx, c, t)
	if err != nil {
		return nil, releaseErr(t, err)
	}
	if rs.Current == "" {
		return nil, Usagef("no release is live on %s yet; hoist push deploys the first one, then hoist %s works", t.Name, command)
	}
	return rs, nil
}

// releaseErr maps what reading the layout found to an exit code: a folder at
// current is a setup question (exit 2).
func releaseErr(t *config.Target, err error) error {
	var cd *deploy.CurrentDirError
	if errors.As(err, &cd) {
		return Usagef("%v; the site was deployed in place there. Deploy releases to a new remote_root and set docroot = %q (hoist docroot links it to the live release), or set strategy = \"filephase\" on target %s", err, t.RemoteRoot, t.Name)
	}
	return Failure(err)
}

// fileSession runs single-file changes (edit, restore of shared/, mark) on
// a release target as plain file operations: they never build a release.
func fileSession(s *Session) *Session {
	if !deploy.IsWholeRelease(s.Strategy) {
		return s
	}
	c := *s
	c.Strategy = deploy.FilePhase{}
	return &c
}

// withoutShared drops items at or below a shared path: they live in shared/, not in a release.
func withoutShared(t *config.Target, items []deploy.Item) []deploy.Item {
	if !t.IsReleases() || len(t.Shared) == 0 {
		return items
	}
	var out []deploy.Item
	for _, it := range items {
		if !inShared(t.Shared, it.Rel) {
			out = append(out, it)
		}
	}
	return out
}

// hookTasks lists the configured tasks per hook, in hook order.
func hookTasks(t *config.Target) map[string][]string {
	out := map[string][]string{}
	for _, h := range []string{config.HookBuild, config.HookBeforeSwitch, config.HookAfterSwitch, config.HookAfterRollback} {
		if h == config.HookBuild && !t.IsReleases() {
			continue
		}
		if names := task.HookNames(t, h); len(names) > 0 {
			out[h] = names
		}
	}
	return out
}

// taskSummary is the status line naming each hook's tasks.
func taskSummary(t *config.Target) []Note {
	hooks := hookTasks(t)
	var parts []string
	for _, h := range []string{config.HookBuild, config.HookBeforeSwitch, config.HookAfterSwitch, config.HookAfterRollback} {
		if names := hooks[h]; len(names) > 0 {
			parts = append(parts, h+": "+strings.Join(names, ", "))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return []Note{muted("tasks  " + strings.Join(parts, " · "))}
}

// liveNotes describe the live release for the target card of status.
func liveNotes(m *meta.Marker, rs *deploy.ReleaseState) []Note {
	notes := releaseStatus(rs)
	if m != nil {
		notes = append(notes, muted(MarkerSummary(m)))
	}
	if rs != nil && rs.Current != "" && m != nil && m.Release != rs.Current {
		what := "no release"
		if m.Release != "" {
			what = "release " + m.Release
		}
		notes = append(notes, warnNote(fmt.Sprintf("the deploy marker names %s; the next push asks before replacing release %s", what, rs.Current)))
	}
	return notes
}
