package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/editor"
	"github.com/rasalas/hoist/internal/gitdiff"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/prompt"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/spf13/cobra"
)

const defaultMaxEditSize = "5MiB"

var editFlags struct {
	maxSize     string
	yes         bool
	confirmHost string
	trustHost   bool
}

var editCmd = &cobra.Command{
	Use:   "edit <remote-path>",
	Short: "Edit one server file in your editor and upload it with a backup",
	Long: `Download one file from the target, open it in your editor and, once you
close the editor, show the changes and upload them. The path is relative to
the remote root unless it starts with a slash.

The editor is $VISUAL, else $EDITOR, else "code --wait" when VS Code is on
PATH, else vi. The file lives in a private temp folder (hoist-edit-*) that is
removed when hoist exits.

Before uploading, hoist downloads the server file again. If it changed since
you started editing, nothing is uploaded (exit 3) and your edited copy is kept
so you can merge. The upload is backed up in .hoist/backups like a push, so
hoist rollback undoes it; the deploy marker does not move.

Uploading is confirmed like a push: LIVE targets need the host name typed (or
--confirm-host HOST); others accept --yes. hoist edit needs a terminal and has
no --json mode. Directories, binary files, files above --max-size, files
below .hoist/ and files that do not exist yet are refused.`,
	Example: `  hoist edit .htaccess
  hoist edit wp-config.php --confirm-host www.example.com
  hoist edit /etc/php/conf.d/custom.ini
  VISUAL="nano" hoist edit -t staging robots.txt --yes`,
	Args: cobra.ExactArgs(1),
	RunE: runEdit,
}

func init() {
	f := editCmd.Flags()
	f.StringVar(&editFlags.maxSize, "max-size", defaultMaxEditSize, "refuse files larger than this (e.g. 512K, 5MiB)")
	f.BoolVarP(&editFlags.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&editFlags.confirmHost, "confirm-host", "", "confirm a LIVE target by its host name, skipping the prompt")
	f.BoolVar(&editFlags.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	rootCmd.AddCommand(editCmd)
}

// Swapped in tests.
var (
	promptLine  = prompt.Line
	promptYesNo = prompt.YesNo
)

var (
	errEditDrift = errors.New("the server file changed since you started editing")
	errEditSame  = errors.New("the server already has this content")
)

// editSession is one file being edited in a private temp folder.
type editSession struct {
	sess   *session
	client remote.Client
	auth   string
	remote string // remote path
	rel    string // below the remote root, or the absolute path outside it
	dir    string // private temp folder
	file   string
	orig   []byte
	local  string // working-tree file, when git tracks it
	keep   bool   // leave the temp folder behind (drift)
}

func runEdit(cmd *cobra.Command, args []string) error {
	if !ui.stdinTTY || !isTerminal(os.Stdout.Fd()) {
		return usagef("hoist edit needs a terminal for the editor; there is no --json or CI mode")
	}
	limit, err := format.ParseSize(editFlags.maxSize)
	if err != nil {
		return usagef("--max-size: %v", err)
	}
	s, err := loadSession()
	if err != nil {
		return err
	}
	t := s.target
	if editFlags.confirmHost != "" && !hostMatches(editFlags.confirmHost, t.Host) {
		return usagef("--confirm-host %q does not match the target host", editFlags.confirmHost)
	}
	preconfirmed := editFlags.confirmHost != "" || (editFlags.yes && !t.IsLive())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	conn := newConnector(t, editFlags.trustHost)
	client, err := conn.dial(ctx)
	if err != nil {
		return failure(err)
	}
	defer client.Close()
	e, err := openEdit(s, client, args[0], limit)
	if err != nil {
		return err
	}
	defer e.cleanup()
	e.auth = conn.AuthSource()

	if err := e.runEditor(ctx); err != nil {
		return err
	}
	if content, err := e.content(); err != nil {
		return failure(err)
	} else if bytes.Equal(content, e.orig) {
		fmt.Fprintln(term.W, "No changes; nothing uploaded.")
		return nil
	}
	if ui.interactive && !preconfirmed {
		return e.runTUI()
	}
	_, err = e.runPlain(ctx, preconfirmed)
	return err
}

// openEdit checks the remote file and downloads it into a private temp folder.
func openEdit(s *session, c remote.Client, arg string, limit int64) (*editSession, error) {
	t := s.target
	p := path.Clean(remoteDir(t.RemoteRoot, []string{arg}))
	for _, seg := range strings.Split(p, "/") {
		if seg == ".hoist" {
			return nil, usagef("%s is below .hoist/, where hoist keeps its deploy marker; hoist edit leaves it alone", p)
		}
	}
	ent, err := c.Stat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, usagef("%s does not exist on the server; hoist edit only changes existing files and cannot create new ones", p)
	case err != nil:
		return nil, failure(fmt.Errorf("check %s: %w", p, err))
	case ent.IsDir:
		return nil, usagef("%s is a directory; hoist edit opens a single file", p)
	case ent.Size > limit:
		return nil, usagef("%s is %s, above the --max-size limit of %s", p, format.Size(ent.Size), format.Size(limit))
	}
	var buf bytes.Buffer
	if err := c.Download(p, &buf, limit+1); err != nil {
		return nil, failure(fmt.Errorf("download %s: %w", p, err))
	}
	data := buf.Bytes()
	if int64(len(data)) > limit {
		return nil, usagef("%s is larger than the --max-size limit of %s", p, format.Size(limit))
	}
	if bytes.IndexByte(data[:min(len(data), 8<<10)], 0) >= 0 {
		return nil, usagef("%s looks like a binary file (it contains NUL bytes); hoist edit only opens text files", p)
	}
	dir, err := os.MkdirTemp("", "hoist-edit-*")
	if err != nil {
		return nil, failure(err)
	}
	e := &editSession{sess: s, client: c, remote: p, rel: p, dir: dir, file: filepath.Join(dir, path.Base(p)), orig: data}
	if err := os.WriteFile(e.file, data, 0o600); err != nil {
		e.cleanup()
		return nil, failure(err)
	}
	if rel, ok := remote.Rel(t.RemoteRoot, p); ok {
		e.rel = rel
		local := filepath.Join(t.LocalDir(s.project.Root), filepath.FromSlash(rel))
		if gitdiff.Tracked(local) {
			e.local = local
		}
	}
	return e, nil
}

func (e *editSession) cleanup() {
	if !e.keep {
		_ = os.RemoveAll(e.dir)
	}
}

func (e *editSession) content() ([]byte, error) {
	_ = os.Chmod(e.file, 0o600) // editors that save by renaming may widen it
	return os.ReadFile(e.file)
}

func (e *editSession) editorCmd() (*exec.Cmd, error) {
	cmd, err := editor.Command(e.file)
	if err != nil {
		return nil, usageErr(err)
	}
	return cmd, nil
}

func (e *editSession) runEditor(ctx context.Context) error {
	cmd, err := e.editorCmd()
	if err != nil {
		return err
	}
	err = cmd.Run()
	if ctx.Err() != nil {
		fmt.Fprintln(term.E, "Aborted; nothing uploaded.")
		return silentExit(exitAbort)
	}
	if err != nil {
		return failure(fmt.Errorf("editor %s: %w; nothing uploaded", filepath.Base(cmd.Path), err))
	}
	return nil
}

func (e *editSession) item(size int) deploy.Item {
	return deploy.Item{Op: deploy.Upload, Kind: gitdiff.Modified, Rel: e.rel, Local: e.file, Remote: e.remote, Size: int64(size)}
}

func (e *editSession) diff(content []byte) string {
	d, err := gitdiff.UnifiedDiff(e.rel+" (server)", e.orig, e.rel+" (edited)", content)
	if err != nil {
		return err.Error()
	}
	return d
}

func (e *editSession) trackedNote() string {
	return fmt.Sprintf("%s is tracked in git: until the working tree has the same content, a push of it stops as changed on the server", e.rel)
}

// prepareOp backs up the server file and checks it against the version that was edited.
func (e *editSession) prepareOp(ctx context.Context) (*op, error) {
	content, err := e.content()
	if err != nil {
		return nil, err
	}
	// Only the raw marker matters here (rollback compares it), so a damaged one does not block.
	_, raw, err := deploy.ReadMarker(e.client, e.sess.target.RemoteRoot)
	if err != nil && raw == nil {
		return nil, err
	}
	o := newOp(e.sess, e.client, deploy.KindEdit)
	o.uploads = []deploy.Item{e.item(len(content))}
	o.base = func(deploy.Item) (deploy.Expect, error) { return deploy.ExpectContent(e.orig), nil }
	o.baseLabel = "when you started editing"
	o.prevMarker = raw
	if err := o.inspect(ctx, nil); err != nil {
		return nil, err
	}
	return o, nil
}

// driftExit explains a server change made while the file was being edited.
func (e *editSession) driftExit(diff string) error {
	e.keep = true
	term.Fail(fmt.Sprintf("%s changed on the server since you started editing; nothing was uploaded.", e.remote))
	if diff != "" {
		fmt.Fprintln(term.W, colorDiff(diff))
	}
	fmt.Fprintf(term.E, "Your edited copy is kept at %s (readable only by you).\nMerge it into the current version with hoist edit, then delete %s.\n", e.file, e.dir)
	return silentExit(exitDrift)
}

// offerWorkingTree asks to copy the uploaded content into the git working tree.
func (e *editSession) offerWorkingTree() {
	if e.local == "" {
		return
	}
	shown := e.local
	if wd, err := os.Getwd(); err == nil {
		if r, err := filepath.Rel(wd, e.local); err == nil && !strings.HasPrefix(r, "..") {
			shown = r
		}
	}
	ok, err := promptYesNo("Also write the new content to "+shown+" in the working tree?", false)
	if err != nil || !ok {
		return
	}
	content, err := e.content()
	if err == nil {
		mode := os.FileMode(0o644)
		if fi, serr := os.Stat(e.local); serr == nil {
			mode = fi.Mode().Perm()
		}
		err = os.WriteFile(e.local, content, mode)
	}
	if err != nil {
		term.Fail("write " + e.local + ": " + err.Error())
		return
	}
	term.Pass("wrote " + e.local)
}

// askLine prompts on the terminal and gives up when ctx ends.
func askLine(ctx context.Context, q string) (string, error) {
	type answer struct {
		s   string
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		s, err := promptLine(q)
		ch <- answer{s, err}
	}()
	select {
	case a := <-ch:
		return a.s, a.err
	case <-ctx.Done():
		fmt.Fprintln(term.E)
		return "", ctx.Err()
	}
}

func (e *editSession) printHeader() {
	st := term.T.Styles
	t := e.sess.target
	badge := envLabel(t)
	if !term.T.Plain {
		badge = st.BadgeStaging.Render(badge)
		if t.IsLive() {
			badge = st.BadgeLive.Render(envLabel(t))
		}
	}
	label := func(x string) string { return st.TextMuted.Render(fmt.Sprintf("%-7s", x)) }
	fmt.Fprintln(term.W, st.AppTitle.Render("hoist edit"))
	fmt.Fprintf(term.W, "%s %s  %s\n", label("target:"), badge, t.URL())
	fmt.Fprintf(term.W, "%s %s\n\n", label("file:"), e.remote)
}

// runPlain shows the diff, asks what to do and uploads. It returns a one-line result.
func (e *editSession) runPlain(ctx context.Context, preconfirmed bool) (string, error) {
	aborted := func() (string, error) {
		fmt.Fprintln(term.E, "Aborted; nothing uploaded.")
		return "", silentExit(exitAbort)
	}
	e.printHeader()
	for {
		content, err := e.content()
		if err != nil {
			return "", failure(err)
		}
		if bytes.Equal(content, e.orig) {
			fmt.Fprintln(term.W, "No changes left; nothing uploaded.")
			return "no changes", nil
		}
		fmt.Fprintln(term.W, colorDiff(e.diff(content)))
		fmt.Fprintln(term.W)
		if e.local != "" {
			term.Warn(e.trackedNote())
		}
		if preconfirmed {
			break
		}
		a, err := askLine(ctx, "[u]pload, [e]dit again or [q]uit? ")
		if err != nil {
			return aborted()
		}
		a = strings.ToLower(a)
		if a == "u" || a == "upload" {
			break
		}
		if a == "e" || a == "edit" {
			if err := e.runEditor(ctx); err != nil {
				return "", err
			}
			continue
		}
		return aborted()
	}
	t := e.sess.target
	if !preconfirmed {
		if err := confirmPlain(t.IsLive(), t.Host, "upload"); err != nil {
			return "", err
		}
	}
	o, err := e.prepareOp(ctx)
	if err != nil {
		return "", failure(err)
	}
	defer o.discard()
	if drift := o.drift(o.uploads, nil); len(drift) > 0 {
		return "", e.driftExit(o.diff(drift[0]))
	}
	if len(o.uploads) == 0 {
		fmt.Fprintln(term.W, "The server already has this content; nothing uploaded.")
		return "server already up to date", nil
	}
	if err := executePlain(ctx, o, o.uploads, nil, false, newRunReport("edit", nil)); err != nil {
		return "", err
	}
	e.offerWorkingTree()
	return fmt.Sprintf("Uploaded %s (backup %s)", e.rel, o.backupID), nil
}

// runTUI reviews the change in the push screen; e reopens the editor there.
func (e *editSession) runTUI() error {
	var (
		o         *op
		last      *deploy.Outcome
		driftDiff string
		empty     bool
	)
	t := e.sess.target
	in := tui.PushInput{
		Theme: term.T, Target: targetInfo(e.sess), Title: "edit", Verb: "Upload", Temp: t.TempFile(),
		Connect: func(context.Context, *tui.Bridge) (remote.Client, string, error) { return e.client, e.auth, nil },
		Prepare: func(ctx context.Context, c remote.Client, progress func(string)) (*tui.Review, error) {
			content, err := e.content()
			if err != nil {
				return nil, err
			}
			r := &tui.Review{RangeLabel: e.remote}
			if empty = bytes.Equal(content, e.orig); empty {
				r.Empty = "No changes left; nothing to upload."
				return r, nil
			}
			r.Uploads, r.Diff = []deploy.Item{e.item(len(content))}, e.diff(content)
			if e.local != "" {
				r.Notices = append(r.Notices, e.trackedNote())
			}
			return r, nil
		},
		Execute: func(ctx context.Context, c remote.Client, ups, dels []deploy.Item, clean bool, on func(deploy.Event)) deploy.Outcome {
			if o != nil {
				o.finish(last)
			}
			var err error
			if o, err = e.prepareOp(ctx); err != nil {
				o = nil
				return deploy.Outcome{State: deploy.Unchanged, Stage: deploy.StageUpload, Err: err}
			}
			if drift := o.drift(o.uploads, nil); len(drift) > 0 {
				driftDiff = o.diff(drift[0])
				return deploy.Outcome{State: deploy.Unchanged, Err: errEditDrift}
			}
			if len(o.uploads) == 0 {
				return deploy.Outcome{State: deploy.Unchanged, Err: errEditSame}
			}
			out, _ := o.execute(ctx, o.uploads, nil, false, on)
			last = &out
			return out
		},
		Edit: func() *exec.Cmd {
			cmd, err := e.editorCmd()
			if err != nil {
				return nil
			}
			return cmd
		},
		Final: func(out deploy.Outcome) bool {
			return errors.Is(out.Err, errEditDrift) || errors.Is(out.Err, errEditSame)
		},
	}
	res, err := tui.RunPush(in)
	if err != nil {
		return failure(err)
	}
	if res.Outcome != nil && errors.Is(res.Outcome.Err, errEditDrift) {
		o.discard()
		return e.driftExit(driftDiff)
	}
	if res.Outcome != nil && errors.Is(res.Outcome.Err, errEditSame) {
		o.discard()
		fmt.Fprintln(term.W, "The server already has this content; nothing uploaded.")
		return nil
	}
	if res.Outcome == nil && res.PrepareErr == nil && res.ConnectErr == nil && empty {
		fmt.Fprintln(term.W, "No changes left; nothing uploaded.")
		return nil
	}
	if res.Outcome != nil && o == nil {
		return failure(res.Outcome.Err)
	}
	if err := finishTUI(res, nil, o, "upload"); err != nil {
		return err
	}
	if res.Outcome != nil && res.Outcome.State == deploy.Complete {
		e.offerWorkingTree()
	}
	return nil
}

// browseEdit runs hoist edit from hoist browse, with the TUI suspended.
func browseEdit(s *session) func(remote.Client, string) (string, error) {
	return func(c remote.Client, p string) (string, error) {
		limit, _ := format.ParseSize(defaultMaxEditSize)
		ctx := context.Background()
		pause := func(err error) (string, error) {
			var ee *exitError
			if errors.As(err, &ee) && ee.err != nil {
				term.Fail(ee.err.Error())
			}
			_, _ = promptLine("Press enter to return to hoist browse. ")
			if ee != nil && ee.err == nil {
				return "", fmt.Errorf("%s: nothing uploaded (exit %d)", p, ee.code)
			}
			return "", err
		}
		e, err := openEdit(s, c, p, limit)
		if err != nil {
			return pause(err)
		}
		defer e.cleanup()
		if err := e.runEditor(ctx); err != nil {
			return pause(err)
		}
		if content, err := e.content(); err != nil {
			return pause(failure(err))
		} else if bytes.Equal(content, e.orig) {
			return "No changes to " + path.Base(p), nil
		}
		note, err := e.runPlain(ctx, false)
		if err != nil {
			return pause(err)
		}
		return note, nil
	}
}
