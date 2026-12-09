package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/term"
	"github.com/rasalas/hoist/internal/ui/format"
	"github.com/spf13/cobra"
)

var remoteFlags struct {
	trustHost bool
}

var lsCmd = &cobra.Command{
	Use:   "ls [remote-path]",
	Short: "List a remote directory",
	Long: `List a directory on the target. Paths are relative to the target's remote
root unless they start with a slash. For an interactive tree with preview and
download, use hoist browse.`,
	Example: `  hoist ls
  hoist ls wp-content/themes
  hoist ls /`,
	Args: cobra.MaximumNArgs(1),
	RunE: runLs,
}

var browseCmd = &cobra.Command{
	Use:   "browse [remote-path]",
	Short: "Browse the remote side in a TUI: tree, preview, download",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runBrowse,
}

func init() {
	for _, c := range []*cobra.Command{lsCmd, browseCmd} {
		c.Flags().BoolVar(&remoteFlags.trustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
		rootCmd.AddCommand(c)
	}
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

func runLs(cmd *cobra.Command, args []string) error {
	s, err := loadSession()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	client, err := newConnector(s.target, remoteFlags.trustHost).dial(ctx)
	if err != nil {
		return failure(err)
	}
	defer client.Close()
	dir := remoteDir(s.target.RemoteRoot, args)
	entries, err := client.List(dir)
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
			size, name, kind = "-", st.TextPrimary.Render(e.Name+"/"), "dir"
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

func runBrowse(cmd *cobra.Command, args []string) error {
	if !ui.interactive {
		return usagef("hoist browse needs an interactive terminal; use hoist ls for plain output")
	}
	s, err := loadSession()
	if err != nil {
		return err
	}
	return runBrowseTUI(s, remoteDir(s.target.RemoteRoot, args))
}
