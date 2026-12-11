package app

import (
	"fmt"
	"strings"

	"github.com/rasalas/hoist/internal/config"
)

// vscodeIgnored names the sftp.json fields of workflows hoist replaces
// (uploadOnSave, watcher, …); they never warn on a run (ADR 051).
func vscodeIgnored(t *config.Target) string {
	if len(t.VSCodeIgnored) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: hoist ignores these %s fields on purpose:", t.Name, config.VSCodeFile)
	for _, f := range t.VSCodeIgnored {
		fmt.Fprintf(&b, "\n  %s: %s", f, config.VSCodeReplaced(f))
	}
	return b.String()
}
