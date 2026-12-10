package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/rasalas/hoist/internal/ui/tui"
	"github.com/spf13/cobra"
)

type remoteOptions struct {
	trustHost bool
}

func newLsCmd(c *cli) *cobra.Command {
	o := &remoteOptions{}
	cmd := &cobra.Command{
		Use:   "ls [remote-path]",
		Short: "List a remote directory",
		Long: `List a directory on the target. Paths are relative to the target's remote
root unless they start with a slash. To navigate, download and edit
interactively, use hoist browse.`,
		Example: `  hoist ls
  hoist ls wp-content/themes
  hoist ls /`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return c.runLs(cmd, args, o) },
	}
	cmd.Flags().BoolVar(&o.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
}

func newBrowseCmd(c *cli) *cobra.Command {
	o := &remoteOptions{}
	cmd := &cobra.Command{
		Use:   "browse [remote-path]",
		Short: "Browse the remote side: navigate, download, edit",
		Args:  cobra.MaximumNArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return c.runBrowse(cmd, args, o) },
	}
	cmd.Flags().BoolVar(&o.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
}

// remoteDir resolves a user-supplied path against the remote root.
func remoteDir(root string, args []string) string {
	if len(args) == 0 || args[0] == "" || args[0] == "." {
		if root == "" {
			return "."
		}
		return root
	}
	if strings.HasPrefix(args[0], "/") {
		return args[0]
	}
	return remote.Join(root, args[0])
}

func (c *cli) runLs(cmd *cobra.Command, args []string, o *remoteOptions) error {
	s, err := c.loadSession()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	client, err := c.newConnector(s.target, o.trustHost).dial(ctx)
	if err != nil {
		return failure(err)
	}
	defer client.Close()
	dir := remoteDir(s.target.RemoteRoot, args)
	entries, err := client.List(ctx, dir)
	if err != nil {
		return failure(fmt.Errorf("list %s: %w", dir, err))
	}
	sortEntries(entries)
	st := term.T.Styles
	for _, e := range entries {
		size := format.Size(e.Size)
		name := e.Name
		kind := "file"
		if e.IsDir {
			size, name, kind = "-", st.Folder.Render(e.Name+"/"), "dir"
		}
		if e.IsLink {
			kind = "link"
		}
		mod := "-"
		if !e.ModTime.IsZero() {
			mod = e.ModTime.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(term.W, "%-4s  %9s  %16s  %s\n", kind, size, mod, name)
	}
	return nil
}

// sortEntries puts directories first, then sorts by name.
func sortEntries(es []remote.Entry) {
	sort.SliceStable(es, func(i, j int) bool {
		if es[i].IsDir != es[j].IsDir {
			return es[i].IsDir
		}
		return strings.ToLower(es[i].Name) < strings.ToLower(es[j].Name)
	})
}

func (c *cli) runBrowse(cmd *cobra.Command, args []string, o *remoteOptions) error {
	if !c.ui.interactive {
		return usagef("hoist browse needs an interactive terminal; use hoist ls for plain output")
	}
	s, err := c.loadSession()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	scr := c.newScreen("browse", projectMeta(s))
	defer scr.stop()
	t := s.target
	client, conn, err := scr.connect(ctx, t, o.trustHost)
	if err != nil {
		return failure(err)
	}
	client = remote.Reconnecting(client, remote.DialFunc(conn.dial))
	defer client.Close()
	scr.stop()
	scr.print(scr.targetCard(s, connStatus(client, conn)))
	local := t.LocalDir(s.project.Root)
	start := remoteDir(t.RemoteRoot, args)
	if !strings.HasPrefix(start, "/") {
		start = path.Join(remote.Home(client), start)
	}
	in := pickerInput(ctx, s, client, tui.Browse, start)
	root := t.RemoteRoot
	if !strings.HasPrefix(root, "/") {
		root = path.Join(remote.Home(client), root)
	}
	in.LocalPath = func(remotePath string) string {
		rel, ok := remote.Rel(root, remotePath)
		if !ok {
			return ""
		}
		return c.relPath(filepath.Join(local, filepath.FromSlash(rel)))
	}
	in.Download = func(e remote.Entry, dest string) (string, error) { return download(ctx, client, e, dest) }
	in.Edit = browseEdit(s, client)
	_, err = tui.RunPicker(in, term.Width, term.Height())
	if err != nil && !errors.Is(err, tui.ErrCancelled) {
		return failure(err)
	}
	return nil
}

// pickerInput wires the navigator to a connected client; n creates folders
// through the deploy engine.
func pickerInput(ctx context.Context, s *session, c remote.Client, mode tui.PickMode, start string) tui.PickerInput {
	t := s.target
	return tui.PickerInput{Theme: term.T, Mode: mode, Start: start, Target: t.Name, Live: t.IsLive(), List: func(dir string) ([]remote.Entry, error) { return c.List(ctx, dir) },
		Mkdir: func(dir string) (string, error) {
			id, err := createFolder(ctx, s, c, dir)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Created %s %s hoist rollback %s removes it while empty", dir, term.T.Glyphs.Sep, id), nil
		}}
}

// pickFile and pickDir name what pickRemote looks for.
const (
	pickFile = tui.PickFile
	pickDir  = tui.PickDir
)

// pickRemote lets the user choose a remote path, starting at the remote root.
func pickRemote(ctx context.Context, s *session, c remote.Client, mode tui.PickMode) (string, error) {
	start := s.target.RemoteRoot
	if !strings.HasPrefix(start, "/") {
		start = path.Join(remote.Home(c), start)
	}
	in := pickerInput(ctx, s, c, mode, start)
	in.Title = "Choose the file to edit"
	if mode == pickDir {
		in.Title = "Choose a folder"
	}
	p, err := tui.RunPicker(in, term.Width, term.Height())
	fmt.Fprintln(term.W)
	if rel, ok := strings.CutPrefix(p, strings.TrimSuffix(start, "/")+"/"); ok && mode == pickFile {
		return rel, err // below the remote root: relative, so hoist edit maps it to the working tree
	}
	return p, err
}

// download copies a remote file, or a folder recursively, to dest.
func download(ctx context.Context, c remote.Client, e remote.Entry, dest string) (string, error) {
	dest = expandHome(dest)
	if _, err := os.Stat(dest); err == nil && !e.IsDir {
		return "", fmt.Errorf("%s exists; choose another name", dest)
	}
	files, total := 0, int64(0)
	var get func(e remote.Entry, dest string) error
	get = func(e remote.Entry, dest string) error {
		if e.IsDir {
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return err
			}
			es, err := c.List(ctx, e.Path)
			if err != nil {
				return err
			}
			for _, child := range es {
				if err := get(child, filepath.Join(dest, child.Name)); err != nil {
					return err
				}
			}
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		tmp := dest + ".hoist-download"
		f, err := os.Create(tmp)
		if err != nil {
			return err
		}
		cw := &countWriter{w: f}
		err = c.Download(ctx, e.Path, cw, 0)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("%s: %w", e.Path, err)
		}
		files++
		total += cw.n
		return os.Rename(tmp, dest)
	}
	if err := get(e, dest); err != nil {
		return "", err
	}
	return fmt.Sprintf("Downloaded %d %s (%s) to %s", files, plural(files, "file"), format.Size(total), dest), nil
}

type countWriter struct {
	w interface{ Write([]byte) (int, error) }
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}
