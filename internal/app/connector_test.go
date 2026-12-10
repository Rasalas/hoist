package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/remote/remotetest"
	"github.com/rasalas/hoist/internal/secret"
)

type scriptedPrompter struct{ asked []string }

func (p *scriptedPrompter) PromptSecret(req secret.Request, checked []secret.Check, canStore bool) (string, bool, error) {
	p.asked = append(p.asked, req.Key)
	return "typed-again", false, nil
}

func (p *scriptedPrompter) ConfirmHostKey(remote.HostKeyQuestion) (bool, error) { return false, nil }

func TestRejectedPasswordIsAskedOnce(t *testing.T) {
	t.Parallel()
	rt := &Runtime{LookupEnv: func(k string) (string, bool) { return "stale", k == "HOIST_TEST_PW" }}
	var got []string
	dial := func(_ context.Context, o remote.Options) (remote.Client, error) {
		pw, err := o.Password()
		if err != nil {
			return nil, err
		}
		got = append(got, pw)
		if pw != "typed-again" {
			return nil, &remote.AuthError{Err: errors.New("530 Login incorrect")}
		}
		return remotetest.NewMem(nil), nil
	}

	p := &scriptedPrompter{}
	tg := &config.Target{Name: "web", Protocol: "ftp", Host: "h.example.invalid", User: "u", Password: "env:HOIST_TEST_PW"}
	c := &connector{rt: rt, dialer: dial, target: tg, prompter: p, warn: func(string) {}}
	if _, err := c.dial(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "stale,typed-again" || len(p.asked) != 1 {
		t.Errorf("passwords tried %v, prompts %v", got, p.asked)
	}

	// Without anyone to ask, the rejection is final.
	got = nil
	c = &connector{rt: rt, dialer: dial, target: tg, warn: func(string) {}}
	if _, err := c.dial(context.Background()); err == nil || len(got) != 1 {
		t.Errorf("non-interactive: err %v, tries %v", err, got)
	}
}
