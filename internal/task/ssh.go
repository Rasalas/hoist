package task

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/rasalas/hoist/internal/remote"
)

// SSHExecutor runs tasks on the server. The command line shows only
// `sh -s`; the working folder, the variables and the command travel on
// stdin, so other accounts on a shared host cannot read secrets from ps.
type SSHExecutor struct{ C remote.ShellClient }

func (e SSHExecutor) Supports(s Spec) error {
	if s.Local {
		return fmt.Errorf("task %s runs on this machine", s.Name)
	}
	return nil
}

// ScriptCommand is the command line of every task.
const ScriptCommand = "sh -s"

// Script is what SSHExecutor sends on stdin for s.
func Script(s Spec, dir string) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		b.WriteString("export " + k + "=" + remote.ShellQuote(s.Env[k]) + "\n")
	}
	if dir != "" {
		b.WriteString("cd " + remote.ShellQuote(dir) + " || exit 125\n")
	}
	b.WriteString("exec sh -c " + remote.ShellQuote(s.Command) + " </dev/null 2>&1\n")
	return b.String()
}

func (e SSHExecutor) Exec(ctx context.Context, s Spec, dir string, out io.Writer) (int, error) {
	return e.C.Exec(ctx, ScriptCommand, remote.ExecOptions{Stdin: strings.NewReader(Script(s, dir)), Stdout: out, Stderr: out})
}
