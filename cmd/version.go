package cmd

import (
	"fmt"

	"github.com/rasalas/hoist/internal/version"
	"github.com/spf13/cobra"
)

func newVersionCmd(c *cli) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print hoist's version, commit and build date",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprint(c.rt.Stdout, version.Get().String())
			return err
		},
	}
}
