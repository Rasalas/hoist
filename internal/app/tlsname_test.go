package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

// oneAnswer says yes or no to every question and remembers them.
type oneAnswer struct {
	Nobody
	yes   bool
	mu    sync.Mutex
	asked []string
}

func (a *oneAnswer) YesNo(q string, _ bool) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, q)
	return a.yes, nil
}

type infos struct {
	discard
	mu   sync.Mutex
	info []string
}

func (r *infos) Emit(e Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i, ok := e.(Info); ok {
		r.info = append(r.info, i.Text)
	}
}

func TestTLSServerNameIsOfferedAndSaved(t *testing.T) {
	t.Parallel()
	const shared = "[targets.live]\nprotocol = \"ftp\"\nhost = \"203.0.113.7\"\nuser = \"shop\"\nremote_root = \"/htdocs\"\n"
	cases := []struct {
		name        string
		files       map[string]string
		interactive bool
		yesFlag     bool
		answer      bool
		asked       bool
		saved       string // the file that holds tls_server_name afterwards
	}{
		{"yes writes config.toml", map[string]string{".hoist/config.toml": shared}, true, false, true, true, ".hoist/config.toml"},
		{"no writes nothing", map[string]string{".hoist/config.toml": shared}, true, false, false, true, ""},
		{"--yes asks nothing", map[string]string{".hoist/config.toml": shared}, true, true, true, false, ""},
		{"no terminal asks nothing", map[string]string{".hoist/config.toml": shared}, false, false, true, false, ""},
		{"the local file that sets the host", map[string]string{".hoist/config.toml": shared,
			".hoist/config.local.toml": "[targets.live]\nhost = \"203.0.113.9\"\n"}, true, false, true, true, ".hoist/config.local.toml"},
		{"sftp.json gets a hint", map[string]string{".vscode/sftp.json": `{"name": "live", "host": "203.0.113.7", "protocol": "ftp", "username": "shop", "remotePath": "/htdocs"}`},
			true, false, true, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, body := range tc.files {
				p := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var names []string
			rt := &Runtime{Dir: dir, LookupEnv: func(string) (string, bool) { return "", false },
				Dial: func(_ context.Context, o remote.Options) (remote.Client, error) {
					names = append(names, o.Endpoint.TLSServerName)
					if o.Endpoint.TLSServerName == "" {
						o.CertName("ftp.provider.invalid")
					}
					return remotetest.NewMem(nil), nil
				}}
			ask := &oneAnswer{yes: tc.answer}
			out := &infos{}
			a := &App{RT: rt, Out: out, Ask: ask, Interactive: tc.interactive, Yes: tc.yesFlag}
			p, err := a.LoadProject()
			if err != nil {
				t.Fatal(err)
			}
			tg, err := p.Target("")
			if err != nil {
				t.Fatal(err)
			}
			c, err := a.connect(context.Background(), tg, false)
			if err != nil {
				t.Fatal(err)
			}
			c.Close()
			if got := len(ask.asked) > 0; got != tc.asked {
				t.Fatalf("asked %v", ask.asked)
			}
			if tc.asked && (!strings.Contains(ask.asked[0], `is valid for ftp.provider.invalid. Save tls_server_name = "ftp.provider.invalid" for target live in `) ||
				!strings.Contains(ask.asked[0], " in "+tc.saved)) {
				t.Errorf("question %q", ask.asked[0])
			}
			for name := range tc.files {
				data, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
				has := strings.Contains(string(data), `tls_server_name = "ftp.provider.invalid"`)
				if has != (name == tc.saved) {
					t.Errorf("%s:\n%s", name, data)
				}
			}
			if tc.saved != "" && (len(names) != 2 || names[1] != "ftp.provider.invalid") {
				t.Errorf("dialled with %q; want a verified redial", names)
			}
			if strings.HasSuffix(p.Source, ".json") && (len(out.info) != 1 || !strings.Contains(out.info[0], `"secureOptions": {"servername": "ftp.provider.invalid"}`)) {
				t.Errorf("infos %q", out.info)
			}
		})
	}
}
