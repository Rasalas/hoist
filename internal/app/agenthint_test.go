package app

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
)

type recorder struct {
	mu   sync.Mutex
	busy []string
	pass []string
}

func (r *recorder) Emit(e Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch e := e.(type) {
	case Busy:
		r.busy = append(r.busy, e.Text)
	case Pass:
		r.pass = append(r.pass, e.Text)
	}
}

func TestConnectSaysItWaitsForTheAgent(t *testing.T) {
	t.Parallel()
	for _, slow := range []bool{true, false} {
		rec := &recorder{}
		rt := &Runtime{AgentHint: 10 * time.Millisecond, LookupEnv: func(string) (string, bool) { return "", false },
			Dial: func(_ context.Context, o remote.Options) (remote.Client, error) {
				o.AgentSigning(true)
				if slow {
					time.Sleep(80 * time.Millisecond)
				}
				o.AgentSigning(false)
				return remotetest.NewMem(nil), nil
			}}
		a := &App{RT: rt, Out: rec, Ask: Nobody{}}
		tg := &config.Target{Name: "web", Protocol: config.SSH, Host: "deploy.example.invalid", RemoteRoot: "/www"}
		c, err := a.connect(context.Background(), tg, false)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		got := strings.Join(rec.busy, " | ")
		if slow != strings.Contains(got, "Waiting for the SSH agent") || (slow && !strings.HasPrefix(rec.busy[len(rec.busy)-1], "Connecting to")) {
			t.Errorf("slow %v: %s", slow, got)
		}
	}
}
