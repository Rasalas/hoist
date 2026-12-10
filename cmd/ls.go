package cmd

import (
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

func (c *cli) runLs(cmd *cobra.Command, args []string, o *remoteOptions) error {
	ctx, stop := c.signals()
	defer stop()
	dir := ""
	if len(args) == 1 {
		dir = args[0]
	}
	return c.human().Ls(ctx, dir, o.trustHost)
}

func (c *cli) runBrowse(cmd *cobra.Command, args []string, o *remoteOptions) error {
	a := c.human()
	if !a.Interactive {
		return usagef("hoist browse needs an interactive terminal; use hoist ls for plain output")
	}
	ctx, stop := c.signals()
	defer stop()
	dir := ""
	if len(args) == 1 {
		dir = args[0]
	}
	return a.BrowseRemote(ctx, dir, o.trustHost)
}
