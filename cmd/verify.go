package cmd

import (
	"github.com/rasalas/hoist/internal/app"
	"github.com/rasalas/hoist/internal/ui/presenter"
	"github.com/spf13/cobra"
)

type verifyOptions struct {
	app.VerifyOptions
	json bool
}

func newVerifyCmd(c *cli) *cobra.Command {
	o := &verifyOptions{}
	cmd := &cobra.Command{
		Use:   "verify [paths...]",
		Short: "Check that the server has the files of HEAD",
		Long: `Compare the server with the committed files at HEAD (or --ref) and report
files that are missing or differ. Files deployed through include patterns are
compared with the working tree, since git has no copy of them.

Without arguments every deployable file is checked. --since and --since-date
check only the files changed in that range, including that deleted files are
gone. Paths limit the check to those files and directories.

Sizes are compared first; files of equal size are downloaded and compared by
content unless --fast is given, over --jobs connections at once. --extra also
lists files that exist only on the server, skipping ignored directories and
.hoist/, and files from git that the target's ignore patterns exclude but an
earlier push left on the server. Those are no difference; hoist clean --ignored
removes them.

Exit code 0 means everything matches, 3 means a difference was found.`,
		Example: `  hoist verify
  hoist verify --fast --extra
  hoist verify --since remote
  hoist verify wp-content/themes/shop
  hoist verify -t staging --json`,
		RunE: func(cmd *cobra.Command, args []string) error { return c.runVerify(cmd, args, o) },
	}
	f := cmd.Flags()
	f.StringVar(&o.Range.Since, "since", "", "check only files changed since this ref (\"remote\" for the deploy marker)")
	f.StringVar(&o.Range.SinceDate, "since-date", "", "check only files changed since the last commit before DATE")
	f.StringVar(&o.Ref, "ref", "", "commit to compare with (default HEAD)")
	f.BoolVar(&o.Extra, "extra", false, "also list files that exist only on the server, and ignored files from git still there")
	f.BoolVar(&o.Fast, "fast", false, "compare sizes only, without downloading")
	f.IntVarP(&o.Jobs, "jobs", "j", app.DefaultJobs, "parallel connections for listing and downloading")
	f.BoolVar(&o.json, "json", false, "print the result as JSON")
	f.BoolVar(&o.TrustHost, "trust-host-key", false, "accept and save an unknown SFTP host key")
	return cmd
}

func (c *cli) runVerify(cmd *cobra.Command, args []string, o *verifyOptions) error {
	ctx, stop := c.signals()
	defer stop()
	o.Paths = args
	return c.app(presenter.Options{JSON: o.json}).Verify(ctx, o.VerifyOptions)
}
