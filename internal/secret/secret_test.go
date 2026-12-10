package secret

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type call struct {
	stdin string
	argv  string
}

// fakeRunner mocks `security` and `pass-cli`.
type fakeRunner struct {
	keychain map[string]string // "svc/acct" -> value
	pass     map[string]string
	passErr  error
	calls    []call
}

func (f *fakeRunner) run(_ context.Context, stdin, name string, args ...string) (string, error) {
	f.calls = append(f.calls, call{stdin, name + " " + strings.Join(args, " ")})
	switch name {
	case "security":
		if args[0] == "-i" {
			// add-generic-password -U -s "svc" -a "acct" -l "..." -w "value"
			parts := strings.Split(stdin, `"`)
			f.keychain[parts[1]+"/"+parts[3]] = parts[7]
			return "", nil
		}
		v, ok := f.keychain[args[2]+"/"+args[4]]
		if !ok {
			return "", &ExitError{Code: 44, Stderr: "could not be found"}
		}
		return v + "\n", nil
	case "pass-cli":
		if f.passErr != nil {
			return "", f.passErr
		}
		v, ok := f.pass[args[2]]
		if !ok {
			return "", &ExitError{Code: 1, Stderr: "item not found"}
		}
		return v + "\n", nil
	}
	return "", errors.New("unexpected command " + name)
}

type fakePrompt struct {
	value   string
	store   bool
	asked   int
	checked []Check
	canSave bool
}

func (p *fakePrompt) PromptSecret(_ Request, checked []Check, canStore bool) (string, bool, error) {
	p.asked++
	p.checked, p.canSave = checked, canStore
	return p.value, p.store, nil
}

func newTest(f *fakeRunner, p Prompter, env map[string]string) (*Resolver, *[]string) {
	var warns []string
	r := &Resolver{
		Run:    f.run,
		Getenv: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		Warn:   func(s string) { warns = append(warns, s) },
		Store:  Keychain{Run: f.run},
	}
	if p != nil {
		r.Prompt = p
	}
	return r, &warns
}

func TestExplicitReferences(t *testing.T) {
	f := &fakeRunner{
		keychain: map[string]string{"hoist/u@h": "kc-secret"},
		pass:     map[string]string{"pass://Work/Server/password": "pp-secret"},
	}
	r, _ := newTest(f, nil, map[string]string{"PW": "env-secret"})
	ctx := context.Background()
	for _, c := range []struct{ ref, want string }{
		{"keychain:hoist/u@h", "kc-secret"},
		{"pass://Work/Server/password", "pp-secret"},
		{"env:PW", "env-secret"},
	} {
		ref, want := c.ref, c.want
		res, err := r.Resolve(ctx, Request{Key: ref, Ref: ref})
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		if res.Value != want {
			t.Errorf("%s: got %q", ref, res.Value)
		}
	}
	if got := f.calls[0].argv; got != "security find-generic-password -s hoist -a u@h -w" {
		t.Errorf("keychain argv = %q", got)
	}
	if got := f.calls[1].argv; got != "pass-cli item view pass://Work/Server/password" {
		t.Errorf("pass argv = %q", got)
	}
}

func TestPlaintextWarnsAndWinsOverPrompt(t *testing.T) {
	p := &fakePrompt{value: "typed"}
	r, warns := newTest(&fakeRunner{keychain: map[string]string{}}, p, nil)
	res, err := r.Resolve(context.Background(), Request{Key: "k", Plain: "plain"})
	if err != nil || res.Value != "plain" {
		t.Fatalf("got %q, %v", res.Value, err)
	}
	if p.asked != 0 || len(*warns) != 1 {
		t.Errorf("asked=%d warns=%v", p.asked, *warns)
	}
}

func TestFailedReferenceFallsBackToPlaintext(t *testing.T) {
	r, _ := newTest(&fakeRunner{passErr: &ExitError{Code: 1, Stderr: "not logged in"}}, nil, nil)
	res, err := r.Resolve(context.Background(), Request{Ref: "pass://v/i/f", Plain: "plain"})
	if err != nil || res.Value != "plain" {
		t.Fatalf("got %q, %v", res.Value, err)
	}
}

func TestImplicitKeychainBeforePrompt(t *testing.T) {
	f := &fakeRunner{keychain: map[string]string{"hoist/u@h": "stored"}}
	p := &fakePrompt{value: "typed"}
	r, _ := newTest(f, p, nil)
	res, err := r.Resolve(context.Background(), Request{Key: "k", StoreRef: "keychain:hoist/u@h"})
	if err != nil || res.Value != "stored" || p.asked != 0 {
		t.Fatalf("got %q, %v, asked %d", res.Value, err, p.asked)
	}
}

func TestPromptOnceAndSaveAfterwards(t *testing.T) {
	f := &fakeRunner{keychain: map[string]string{}}
	p := &fakePrompt{value: `p"w\x`, store: true}
	r, _ := newTest(f, p, nil)
	req := Request{Key: "k", Ref: "env:MISSING", StoreRef: "keychain:hoist/u@h"}
	res, err := r.Resolve(context.Background(), req)
	if err != nil || res.Value != `p"w\x` {
		t.Fatalf("got %q, %v", res.Value, err)
	}
	if !p.canSave || len(p.checked) != 2 {
		t.Errorf("canSave=%v checked=%v", p.canSave, p.checked)
	}
	if len(f.keychain) != 0 {
		t.Fatal("must not store before Save is called")
	}
	if err := res.Save(context.Background()); err != nil {
		t.Fatal(err)
	}
	last := f.calls[len(f.calls)-1]
	if last.argv != "security -i" || strings.Contains(last.argv, "p\"w") {
		t.Errorf("secret leaked into argv: %q", last.argv)
	}
	if !strings.Contains(last.stdin, `-w "p\"w\\x"`) {
		t.Errorf("stdin not quoted: %q", last.stdin)
	}
	again, err := r.Resolve(context.Background(), req)
	if err != nil || again.Value != res.Value || p.asked != 1 || again.Save != nil {
		t.Errorf("second resolve: %q %v asked=%d", again.Value, err, p.asked)
	}
}

func TestMissingKeychainRefIsWhereWeSave(t *testing.T) {
	f := &fakeRunner{keychain: map[string]string{}}
	p := &fakePrompt{value: "pw", store: true}
	r, _ := newTest(f, p, nil)
	res, err := r.Resolve(context.Background(), Request{Ref: "keychain:custom/acct", StoreRef: "keychain:hoist/u@h"})
	if err != nil {
		t.Fatal(err)
	}
	if err := res.Save(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.keychain["custom/acct"] != "pw" {
		t.Errorf("saved to wrong place: %v", f.keychain)
	}
}

func TestNoSaveWithoutAStore(t *testing.T) {
	p := &fakePrompt{value: "pw", store: true}
	r, _ := newTest(&fakeRunner{keychain: map[string]string{}}, p, nil)
	r.Store = nil
	res, err := r.Resolve(context.Background(), Request{StoreRef: "keychain:hoist/u@h"})
	if err != nil || p.canSave || res.Save != nil {
		t.Fatalf("err=%v canSave=%v save=%v", err, p.canSave, res.Save != nil)
	}
}

// brokenStore is a Secret Service that is not running (headless Linux).
type brokenStore struct{}

func (brokenStore) Get(context.Context, string, string) (string, error) {
	return "", errors.New("Secret Service unavailable: no D-Bus session")
}
func (brokenStore) Set(context.Context, string, string, string) error {
	panic("hoist must not save to a store it could not read")
}

// Without a working store hoist says so, asks, and offers no saving.
func TestUnavailableStoreFallsBackToThePrompt(t *testing.T) {
	p := &fakePrompt{value: "pw", store: true}
	r, _ := newTest(&fakeRunner{}, p, nil)
	r.Store = brokenStore{}
	for _, req := range []Request{{StoreRef: "keychain:hoist/u@h"}, {Ref: "keychain:hoist/u@h", StoreRef: "keychain:hoist/u@h"}} {
		res, err := r.Resolve(context.Background(), req)
		if err != nil || res.Value != "pw" || p.canSave || res.Save != nil {
			t.Fatalf("%+v: err=%v canSave=%v save=%v", req, err, p.canSave, res.Save != nil)
		}
		if len(p.checked) != 1 || !strings.Contains(p.checked[0].Status, "unavailable") {
			t.Errorf("the prompt should say the store is unavailable: %+v", p.checked)
		}
		r.cache = nil
	}
}

func TestNonInteractiveFailure(t *testing.T) {
	r, _ := newTest(&fakeRunner{keychain: map[string]string{}}, nil, nil)
	_, err := r.Resolve(context.Background(), Request{Label: "Password for x", Ref: "env:NOPE", StoreRef: "keychain:hoist/u@h"})
	if err == nil || !strings.Contains(err.Error(), "$NOPE is unset") {
		t.Fatalf("err = %v", err)
	}
}

func TestBadKeychainRef(t *testing.T) {
	r, _ := newTest(&fakeRunner{}, nil, nil)
	if _, err := r.Lookup(context.Background(), "keychain:nosplit"); err == nil {
		t.Fatal("expected error")
	}
}

func TestDescribe(t *testing.T) {
	if got := Describe("pass://a/b/c", ""); got != "Proton Pass (pass://a/b/c)" {
		t.Errorf("got %q", got)
	}
	if got := Describe("", "x"); got != "plaintext in sftp.json" {
		t.Errorf("got %q", got)
	}
}

func TestRejectedSecretIsAskedAgainOnce(t *testing.T) {
	f := &fakeRunner{keychain: map[string]string{"hoist/u@h": "stale"}}
	p := &fakePrompt{value: "fresh", store: true}
	r, _ := newTest(f, p, nil)
	req := Request{Key: "k", Ref: "keychain:hoist/u@h", StoreRef: "keychain:hoist/u@h"}
	if res, _ := r.Resolve(context.Background(), req); res.Value != "stale" || p.asked != 0 {
		t.Fatalf("first resolve = %q asked %d", res.Value, p.asked)
	}
	r.Reject("k", "rejected the password from macOS Keychain")
	res, err := r.Resolve(context.Background(), req)
	if err != nil || res.Value != "fresh" || p.asked != 1 || !p.canSave || len(p.checked) != 1 || p.checked[0].Source != "server" {
		t.Fatalf("after reject = %q, %v, asked %d, checked %v", res.Value, err, p.asked, p.checked)
	}
	// Saving overwrites the stale Keychain entry the config points at.
	if err := res.Save(context.Background()); err != nil || f.keychain["hoist/u@h"] != "fresh" {
		t.Errorf("save: %v, keychain %v", err, f.keychain)
	}
	if again, _ := r.Resolve(context.Background(), req); again.Value != "fresh" || p.asked != 1 {
		t.Errorf("cached after reprompt = %q asked %d", again.Value, p.asked)
	}
	// Without a prompter a rejected secret is an error, never a loop.
	r2, _ := newTest(f, nil, nil)
	r2.Reject("k", "rejected")
	if _, err := r2.Resolve(context.Background(), req); err == nil {
		t.Error("expected error without a prompt")
	}
}
