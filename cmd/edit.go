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
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/prompt"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/rasalas/hoist/internal/ui/view"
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

Uploading is confirmed like a push in the action row (enter uploads, e opens
the editor again, esc cancels); staging and dev targets accept --yes. hoist
edit needs a terminal and has no --json or --plan mode. Without a path it
opens the remote file picker. Directories, binary files, files above --max-size, files
below .hoist/ and files that do not exist yet are refused.`,
	Example: `  hoist edit .htaccess
  hoist edit
  hoist edit wp-config.php
  hoist edit /etc/php/conf.d/custom.ini
  VISUAL="nano" hoist edit -t staging robots.txt --yes`,
	Args: cobra.MaximumNArgs(1),
	RunE: runEdit,
}

func init() {
	f := editCmd.Flags()
	f.StringVar(&editFlags.maxSize, "max-size", defaultMaxEditSize, "refuse files larger than this (e.g. 512K, 5MiB)")
	f.BoolVarP(&editFlags.yes, "yes", "y", false, "skip the confirmation for staging/dev targets")
	f.StringVar(&editFlags.confirmHost, "confirm-host", "", "removed; confirm in the action row")
	_ = f.MarkHidden("confirm-host")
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
	if editFlags.confirmHost != "" {
		return usagef("--confirm-host was removed: hoist no longer asks for the host name; confirm in the action row (staging and dev also accept --yes)")
	}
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	scr := newScreen("edit", projectMeta(s))
	defer scr.stop()
	client, conn, err := scr.connect(ctx, t, editFlags.trustHost)
	if err != nil {
		return failure(err)
	}
	defer client.Close()
	scr.stop()
	scr.print(scr.targetCard(s, connStatus(client, conn)))
	target := ""
	if len(args) == 1 {
		target = args[0]
	} else {
		if target, err = pickRemote(ctx, s, client, pickFile); err != nil {
			return err
		}
	}
	e, err := openEdit(ctx, s, client, target, limit)
	if err != nil {
		return err
	}
	defer e.cleanup()
	if err := e.runEditor(ctx); err != nil {
		return err
	}
	_, err = e.review(ctx, scr, editFlags.yes && !t.IsLive())
	return err
}

// openEdit checks the remote file and downloads it into a private temp folder.
func openEdit(ctx context.Context, s *session, c remote.Client, arg string, limit int64) (*editSession, error) {
	t := s.target
	p := path.Clean(remoteDir(t.RemoteRoot, []string{arg}))
	if meta.IsReserved(p) {
		if meta.IsLeftover(path.Base(p)) {
			return nil, usagef("%s is a temp file of an interrupted run; hoist clean removes it", p)
		}
		return nil, usagef("%s is below .hoist/, where hoist keeps its deploy marker; hoist edit leaves it alone", p)
	}
	ent, err := c.Stat(ctx, p)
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
	if err := c.Download(ctx, p, &buf, limit+1); err != nil {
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
	_, raw, err := meta.Store{C: e.client, Root: e.sess.target.RemoteRoot}.ReadMarker(ctx)
	if err != nil && raw == nil {
		return nil, err
	}
	o := newOp(e.sess, e.client, deploy.KindEdit)
	o.spec.Uploads = []deploy.Item{e.item(len(content))}
	o.spec.Base = func(deploy.Item) (deploy.Expect, error) { return deploy.ExpectContent(e.orig), nil }
	o.baseLabel = "when you started editing"
	o.spec.PrevMarker = raw
	if err := o.inspect(ctx, nil); err != nil {
		return nil, err
	}
	return o, nil
}

// driftExit explains a server change made while the file was being edited.
func (e *editSession) driftExit(scr *screen, diff string) error {
	e.keep = true
	scr.message(false, e.remote+" changed on the server since you started editing",
		view.Muted("nothing was uploaded"),
		view.Text("your edited copy is kept at "+e.file+" (readable only by you)"),
		view.Muted("merge it into the current version with hoist edit, then delete "+e.dir))
	if diff != "" {
		for _, l := range view.DiffLines(term.T, diff, term.Width, 0) {
			fmt.Fprintln(term.W, l)
		}
		fmt.Fprintln(term.W)
	}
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

// review shows the change, asks and uploads; e reopens the editor. It
// returns a one-line result for hoist browse.
func (e *editSession) review(ctx context.Context, scr *screen, preconfirmed bool) (string, error) {
	t := e.sess.target
	for {
		content, err := e.content()
		if err != nil {
			return "", failure(err)
		}
		if bytes.Equal(content, e.orig) {
			scr.print(term.T.Styles.Muted.Render("No changes; nothing uploaded."))
			return "no changes", nil
		}
		diff := e.diff(content)
		add, del, _ := gitdiff.Count(e.orig, content)
		file := view.File{Path: e.rel, Sym: view.Modified, Add: add, Del: del, Lines: true, Size: int64(len(content))}
		p := view.Plan{Title: "Edit", Meta: []string{e.remote}, Files: []view.File{file}, Body: view.DiffLines(term.T, diff, max(0, term.Width-2), 200)}
		if e.local != "" {
			p.Notes = append(p.Notes, view.Note(term.T, e.trackedNote()))
		}
		scr.print(view.PlanCard(term.T, p, term.Width))
		if preconfirmed {
			break
		}
		if !ui.interactive {
			a, err := askLine(ctx, "[u]pload, [e]dit again or [q]uit? ")
			if err != nil {
				return "", tui.ErrCancelled
			}
			switch strings.ToLower(a) {
			case "u", "upload":
			case "e", "edit":
				if err := e.runEditor(ctx); err != nil {
					return "", err
				}
				continue
			default:
				return "", tui.ErrCancelled
			}
			break
		}
		res, err := tui.RunReview(tui.ReviewInput{Theme: term.T, Verb: "Upload", Target: t.Name, Env: envLabel(t), Plan: p,
			Alt: "Edit again", AltKey: "e", Ask: func(int, int, int64) string { return "Upload " + path.Base(e.remote) + " to " + t.Name + "?" }}, term.Width, term.Height())
		fmt.Fprintln(term.W)
		if err != nil {
			return "", err
		}
		if !res.Alt {
			break
		}
		if err := e.runEditor(ctx); err != nil {
			return "", err
		}
	}
	scr.spin("Backing up and checking " + e.remote)
	o, err := e.prepareOp(ctx)
	scr.stop()
	if err != nil {
		return "", failure(err)
	}
	defer o.discard()
	if len(o.uploads()) == 0 {
		scr.print(term.T.Styles.Muted.Render("The server already has this content; nothing uploaded."))
		return "server already up to date", nil
	}
	confirm := deploy.ConfirmInteractive // the review above asked
	if preconfirmed {
		confirm = deploy.ConfirmYes
	}
	a, err := deploy.Authorize(o.prep, deploy.Request{Uploads: o.uploads(), Confirm: confirm})
	var de *deploy.DriftError
	if errors.As(err, &de) {
		return "", e.driftExit(scr, o.diff(de.States[0]))
	}
	if err != nil {
		return "", usageErr(err)
	}
	f := &flow{scr: scr, o: o, rep: newRunReport("edit", nil), verb: "Upload", prep: "to"}
	if err := f.execute(ctx, a); err != nil {
		return "", err
	}
	e.offerWorkingTree()
	return fmt.Sprintf("Uploaded %s (backup %s)", e.rel, o.backupID()), nil
}

// browseEdit runs hoist edit from hoist browse, with the TUI suspended.
func browseEdit(s *session, c remote.Client) func(string) (string, error) {
	return func(p string) (string, error) {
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
		e, err := openEdit(ctx, s, c, p, limit)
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
		note, err := e.review(ctx, &screen{anim: ui.interactive}, false)
		if err != nil {
			return pause(err)
		}
		return note, nil
	}
}
