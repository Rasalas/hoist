package deploy

import (
	"testing"

	"github.com/rasalas/hoist/internal/remote"
)

// wrapped hides the client's Reconnect, as the app's connection does.
type wrapped struct{ remote.Client }

func (w wrapped) Unwrap() remote.Client { return w.Client }

func TestRetriesFindTheRedialerBehindAWrapper(t *testing.T) {
	f, ups, dels := retryFixture(t)
	fl := &flaky{Client: f.srv, dropUpload: map[string]int{".b.php.hoist-": 1}}
	out := runFlakyWith(t, f, wrapped{fl}, ups, dels)
	if out.State != Complete || fl.reconnects != 1 {
		t.Fatalf("state %s, reconnects %d: %v", out.State, fl.reconnects, out.Err)
	}
}
