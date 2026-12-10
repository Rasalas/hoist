//go:build integration

// Store tests against the Docker servers in testdata/servers.
// Run: go test -tags integration -p 1 ./...
package meta

import (
	"bytes"
	"path"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/remote/testservers"
)

func TestMain(m *testing.M) { testservers.Main(m) }

func TestStoreAgainstServers(t *testing.T) {
	testservers.Each(t, func(t *testing.T, s testservers.Server) {
		root := testservers.Root(t)
		c := s.Dial(t, root)
		st := Store{C: c, Root: root}
		if got, err := st.ReadState(ctx); err != nil || got.Exists || got.Marker != nil {
			t.Fatalf("empty root: %+v, %v", got, err)
		}
		for _, m := range []string{marker, strings.Replace(marker, `"web"`, `"web2"`, 1)} {
			if err := st.WriteMarker(ctx, []byte(m), NewRunID()); err != nil {
				t.Fatalf("WriteMarker: %v", err)
			}
		}
		got, err := st.ReadState(ctx)
		if err != nil || !got.Exists || got.Marker == nil || got.Marker.Target != "web2" || len(got.Leftovers) != 0 {
			t.Fatalf("after two writes: %+v, %v", got, err)
		}
		var buf bytes.Buffer
		if err := c.Download(ctx, HtaccessPath(root), &buf, 0); err != nil || buf.String() != Htaccess {
			t.Errorf(".htaccess = %q, %v", buf.String(), err)
		}
		es, err := c.List(ctx, DirPath(root))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range es {
			if IsLeftover(path.Base(e.Path)) {
				t.Errorf("temp file %s left behind", e.Path)
			}
		}
		if err := st.RemoveMarker(ctx); err != nil {
			t.Fatal(err)
		}
		if got, err := st.ReadState(ctx); err != nil || !got.Exists || got.Marker != nil {
			t.Errorf("after remove: %+v, %v", got, err)
		}
	})
}
