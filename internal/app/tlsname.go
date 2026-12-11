package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/remote"
)

// offerTLSName offers to save tls_server_name = name, a name the certificate
// is valid for with a trusted chain, and then reconnects verified. It asks
// only a person at a terminal without --yes, and writes nothing without a yes.
func (a *App) offerTLSName(ctx context.Context, t *config.Target, d *connector, name string, c remote.Client, err error) (remote.Client, error) {
	d.certName = ""
	if !a.Interactive || a.Yes || t.TLSServerName != "" {
		return c, err
	}
	p, perr := a.LoadProject()
	if perr != nil {
		return c, err
	}
	if strings.HasSuffix(p.Source, ".json") {
		a.emit(Info{Text: fmt.Sprintf(`to verify the certificate, add "secureOptions": {"servername": %q} to %s; hoist init --from-vscode carries it into tls_server_name`, name, p.Source)})
		return c, err
	}
	// The file whose table sets the host, the local override first; else
	// the one that defines the target.
	file, fallback := "", ""
	for _, f := range []string{p.Local, p.Source} {
		if f == "" {
			continue
		}
		defined, host := config.TargetTable(filepath.Join(p.Root, filepath.FromSlash(f)), t.Name)
		if defined && host && file == "" {
			file = f
		}
		if defined && (fallback == "" || f == p.Source) {
			fallback = f
		}
	}
	if file == "" {
		file = fallback
	}
	if file == "" {
		return c, err
	}
	q := fmt.Sprintf("The certificate of %s is valid for %s. Save tls_server_name = %q for target %s in %s, so hoist verifies it against that name?",
		t.Host, name, name, t.Name, file)
	if ok, qerr := a.Ask.YesNo(q, false); qerr != nil || !ok {
		return c, err
	}
	if werr := config.SetTLSServerName(filepath.Join(p.Root, filepath.FromSlash(file)), t.Name, name); werr != nil {
		a.emit(Warn{Text: "tls_server_name was not saved: " + werr.Error(), Now: true})
		return c, err
	}
	a.emit(Pass{Text: fmt.Sprintf("saved tls_server_name = %q in %s", name, file)})
	if c != nil {
		_ = c.Close()
	}
	t.TLSServerName = name
	return d.dial(ctx)
}
