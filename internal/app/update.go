package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/private"
	"github.com/rasalas/hoist/internal/update"
	"github.com/rasalas/hoist/internal/version"
)

// UpdateOptions are the flags of hoist update.
type UpdateOptions struct {
	Version string // "" means the latest release
	Check   bool   // only report
}

// Update replaces this binary with a release from GitHub (ADR 049): the
// archive for this OS and architecture, checked against checksums.txt.
func (a *App) Update(ctx context.Context, o UpdateOptions) error {
	cur := a.RT.Version
	gh := update.New(a.RT.HTTP)
	want := strings.TrimPrefix(o.Version, "v")
	if want == "" {
		a.emit(Busy{Text: "Asking GitHub for the latest release", Ellipsis: true})
		latest, err := gh.Latest(ctx)
		a.emit(Idle{})
		if err != nil {
			return Failure(err)
		}
		want = latest
	}
	if o.Check {
		a.emit(updateCheck(cur, want, o.Version != ""))
		return nil
	}
	if want == cur || (o.Version == "" && a.RT.Release && !update.Newer(want, cur)) {
		a.emit(Message{Kind: MessageOK, Title: []string{"hoist " + cur + " is up to date"}})
		return nil
	}
	exe, err := a.executable()
	if err != nil {
		return Failure(fmt.Errorf("find the running hoist: %w", err))
	}
	if err := a.updatable(exe, want); err != nil {
		return err
	}
	a.emit(Busy{Text: "Downloading hoist " + want, Detail: []string{runtime.GOOS + "/" + runtime.GOARCH}, Ellipsis: true})
	bin, err := gh.Binary(ctx, want, runtime.GOOS, runtime.GOARCH)
	a.emit(Idle{})
	if err != nil {
		return Failure(err)
	}
	if err := update.Replace(exe, bin, runtime.GOOS); err != nil {
		return Failure(fmt.Errorf("replace %s: %w", exe, err))
	}
	a.emit(Message{Kind: MessageOK, Title: []string{"Updated hoist " + cur + " → " + want}, Notes: []Note{muted(exe)}})
	return nil
}

func updateCheck(cur, want string, pinned bool) Message {
	switch {
	case want == cur:
		return Message{Kind: MessageOK, Title: []string{"hoist " + cur + " is up to date"}}
	case pinned || update.Newer(want, cur) || cur == version.Dev:
		cmd := "hoist update"
		if pinned {
			cmd += " --version " + want
		}
		return Message{Kind: MessageWarn, Title: []string{"hoist " + want + " is available", "you have " + cur},
			Notes: []Note{textNote("run " + cmd)}}
	}
	return Message{Kind: MessageOK, Title: []string{"hoist " + cur + " is newer than the latest release " + want}}
}

func (a *App) executable() (string, error) {
	find := a.RT.Executable
	if find == nil {
		find = os.Executable
	}
	exe, err := find()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// updatable refuses binaries that another tool manages or hoist cannot write.
func (a *App) updatable(exe, want string) error {
	slash := filepath.ToSlash(exe)
	switch {
	case strings.Contains(slash, "/Cellar/") || strings.Contains(slash, "/linuxbrew/"):
		return Usagef("%s was installed with Homebrew; update it there:\n  brew upgrade hoist", exe)
	case !a.RT.Release && a.RT.Version != version.Dev:
		return Usagef("this hoist was installed with go install; update it the same way:\n  go install github.com/rasalas/hoist@v%s", want)
	case !a.RT.Release:
		return Usagef("this hoist was built from source (%s); build it again from a newer checkout,\n"+
			"or install a release: https://github.com/%s#install", exe, update.Repo)
	}
	if err := update.Writable(exe); err != nil {
		if errors.Is(err, update.ErrNotWritable) && runtime.GOOS == "windows" {
			return Usagef("%v, so hoist cannot replace itself there.\n"+
				"Run it as a user who may write there, or reinstall into a folder you own: https://github.com/%s#install", err, update.Repo)
		}
		if errors.Is(err, update.ErrNotWritable) {
			return Usagef("%v, so hoist cannot replace itself there.\n"+
				"Run it as the folder's owner (for example: sudo hoist update), or reinstall into a folder you own:\n"+
				"  curl -fsSL https://raw.githubusercontent.com/%s/main/install.sh | sh", err, update.Repo)
		}
		return Failure(err)
	}
	return nil
}

// UpdateCheck is the daily check behind the update notice: at most one
// request a day, at most one notice a day, never on the command's path.
type UpdateCheck struct {
	rt   *Runtime
	path string
	st   updateState
	done chan struct{}
}

type updateState struct {
	Checked  time.Time `json:"checked"`
	Latest   string    `json:"latest"`
	Notified time.Time `json:"notified"`
}

const (
	updateEvery   = 24 * time.Hour
	updateTimeout = 3 * time.Second
)

// StartUpdateCheck reads the cache and, when a day has passed, asks GitHub
// for the latest release in the background. It returns nil when nothing is due.
func StartUpdateCheck(rt *Runtime) *UpdateCheck {
	dir, err := rt.cacheDir()
	if err != nil {
		return nil
	}
	u := &UpdateCheck{rt: rt, path: filepath.Join(dir, "update.json")}
	if b, err := os.ReadFile(u.path); err == nil {
		_ = json.Unmarshal(b, &u.st)
	}
	now := rt.now()
	if now.Sub(u.st.Checked) < updateEvery {
		if now.Sub(u.st.Notified) < updateEvery {
			return nil
		}
		return u
	}
	u.done = make(chan struct{})
	go func() {
		defer close(u.done)
		ctx, cancel := context.WithTimeout(context.Background(), updateTimeout)
		defer cancel()
		latest, err := update.New(rt.HTTP).Latest(ctx)
		if err != nil && ctx.Err() != nil {
			return // too slow: ask again next time
		}
		u.st.Checked = now
		if err == nil {
			u.st.Latest = latest
		}
		u.save()
	}()
	return u
}

// Notice waits up to wait for a running check and returns the notice to
// print, or "".
func (u *UpdateCheck) Notice(wait time.Duration) string {
	if u == nil {
		return ""
	}
	if u.done != nil {
		select {
		case <-u.done:
		case <-time.After(wait):
			return ""
		}
	}
	now := u.rt.now()
	if u.st.Latest == "" || !update.Newer(u.st.Latest, u.rt.Version) || now.Sub(u.st.Notified) < updateEvery {
		return ""
	}
	u.st.Notified = now
	u.save()
	return fmt.Sprintf("hoist %s is available (you have %s): run hoist update", u.st.Latest, u.rt.Version)
}

func (u *UpdateCheck) save() {
	b, _ := json.Marshal(u.st)
	if private.MkdirAll(filepath.Dir(u.path)) == nil {
		_ = private.WriteFile(u.path, b)
	}
}
