// Package secret resolves passwords from references, sftp.json or a prompt.
package secret

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Runner executes an external command and returns its stdout.
type Runner func(ctx context.Context, stdin string, name string, args ...string) (string, error)

// ExecRunner runs commands with os/exec.
func ExecRunner(ctx context.Context, stdin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", &ExitError{Code: ee.ExitCode(), Stderr: strings.TrimSpace(errb.String())}
		}
		return "", err
	}
	return out.String(), nil
}

// ExitError is a failed external command.
type ExitError struct {
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	if e.Stderr != "" {
		return fmt.Sprintf("exit status %d: %s", e.Code, e.Stderr)
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

// ErrNotFound means the store has no such item.
var ErrNotFound = errors.New("not found")

// Request describes one secret to resolve.
type Request struct {
	Key      string // cache key, unique per secret
	Label    string // human description, e.g. "Password for sftp://u@h:22"
	Ref      string // explicit reference from the config
	Plain    string // plaintext from sftp.json
	StoreRef string // keychain reference used for implicit lookup and saving
	// Store names where a prompted secret can be saved ("" when it cannot).
	Store string
}

// Check records one store that was tried before prompting.
type Check struct {
	Source string
	Status string
}

// Prompter asks the user for a secret. canStore is false when saving is unavailable.
type Prompter interface {
	PromptSecret(req Request, checked []Check, canStore bool) (value string, store bool, err error)
}

// Result is a resolved secret.
type Result struct {
	Value  string
	Source string // human-readable origin, never the secret
	// Save writes a prompted secret to the credential store. Nil unless the user opted in;
	// callers run it only after the login succeeded.
	Save func(ctx context.Context) error
}

// ErrUnavailable means no source produced the secret and prompting was impossible.
var ErrUnavailable = errors.New("no secret available")

// Resolver resolves secrets in order: explicit reference, plaintext from
// sftp.json, implicit credential store entry, interactive prompt. Results
// are cached for the lifetime of the Resolver, so the user is asked at most
// once per secret.
type Resolver struct {
	Run    Runner // pass-cli
	Getenv func(string) (string, bool)
	Prompt Prompter // nil when not interactive
	Warn   func(string)
	// Store holds keychain: references; nil when this system has none (and in tests).
	Store Store

	cache    map[string]Result
	rejected map[string]string // key -> why; the next Resolve goes straight to the prompt
}

// Reject forgets a secret the server refused, so the next Resolve for key
// asks the user again instead of reusing it or reading the same store.
func (r *Resolver) Reject(key, why string) {
	delete(r.cache, key)
	if r.rejected == nil {
		r.rejected = map[string]string{}
	}
	r.rejected[key] = why
}

// NewResolver returns a resolver using real commands and the environment;
// the caller sets Store.
func NewResolver(p Prompter, warn func(string)) *Resolver {
	return &Resolver{Run: ExecRunner, Getenv: os.LookupEnv, Prompt: p, Warn: warn}
}

// Resolve returns the secret for req.
func (r *Resolver) Resolve(ctx context.Context, req Request) (Result, error) {
	if res, ok := r.cache[req.Key]; ok && req.Key != "" {
		return res, nil
	}
	res, err := r.resolve(ctx, req)
	if err != nil {
		return Result{}, err
	}
	if r.cache == nil {
		r.cache = map[string]Result{}
	}
	if req.Key != "" {
		r.cache[req.Key] = Result{Value: res.Value, Source: res.Source}
	}
	return res, nil
}

// Describe names the configured source without contacting any store.
func Describe(ref, plain string) string {
	switch {
	case ref != "":
		return SourceName(ref) + " (" + ref + ")"
	case plain != "":
		return "plaintext in sftp.json"
	default:
		return "prompt"
	}
}

// SourceName is a short human name for a reference's store.
func SourceName(ref string) string {
	switch {
	case strings.HasPrefix(ref, "keychain:"):
		return StoreName()
	case strings.HasPrefix(ref, "pass://"):
		return "Proton Pass"
	case strings.HasPrefix(ref, "env:"):
		return "env $" + strings.TrimPrefix(ref, "env:")
	default:
		return "unknown"
	}
}

func (r *Resolver) resolve(ctx context.Context, req Request) (Result, error) {
	var checked []Check
	storeRef := req.StoreRef
	usable := r.Store != nil

	if why, ok := r.rejected[req.Key]; ok {
		delete(r.rejected, req.Key)
		if strings.HasPrefix(req.Ref, "keychain:") {
			storeRef = req.Ref
		}
		if r.Prompt == nil {
			return Result{}, fmt.Errorf("%s: %s", req.Label, why)
		}
		return r.ask(req, []Check{{"server", why}}, storeRef, r.Store != nil)
	}

	if req.Ref != "" {
		v, err := r.Lookup(ctx, req.Ref)
		if err == nil {
			return Result{Value: v, Source: SourceName(req.Ref)}, nil
		}
		checked = append(checked, Check{SourceName(req.Ref), describeErr(err)})
		if strings.HasPrefix(req.Ref, "keychain:") {
			storeRef = req.Ref // save where the config expects it
			usable = errors.Is(err, ErrNotFound)
		}
	}
	if req.Plain != "" {
		if r.Warn != nil {
			r.Warn("using plaintext password from sftp.json; run `hoist init --from-vscode` to move it to the " + StoreName())
		}
		return Result{Value: req.Plain, Source: "sftp.json (plaintext)"}, nil
	}
	if usable && storeRef != "" && storeRef != req.Ref {
		v, err := r.Lookup(ctx, storeRef)
		if err == nil {
			return Result{Value: v, Source: SourceName(storeRef)}, nil
		}
		checked = append(checked, Check{StoreName(), describeErr(err) + " (" + strings.TrimPrefix(storeRef, "keychain:") + ")"})
		// No store to save to either: a headless Linux without a Secret Service.
		usable = errors.Is(err, ErrNotFound)
	}
	if r.Prompt == nil {
		msg := ErrUnavailable.Error()
		for _, c := range checked {
			msg += fmt.Sprintf("; %s: %s", c.Source, c.Status)
		}
		return Result{}, fmt.Errorf("%s: %s (run interactively or configure a password reference)", req.Label, msg)
	}
	return r.ask(req, checked, storeRef, usable)
}

func (r *Resolver) ask(req Request, checked []Check, storeRef string, usable bool) (Result, error) {
	canStore := usable && r.Store != nil && storeRef != ""
	if canStore {
		req.Store = StoreName()
	}
	v, store, err := r.Prompt.PromptSecret(req, checked, canStore)
	if err != nil {
		return Result{}, err
	}
	res := Result{Value: v, Source: "prompt"}
	if store && canStore {
		ref := storeRef
		res.Save = func(ctx context.Context) error { return r.Save(ctx, ref, v) }
	}
	return res, nil
}

func describeErr(err error) string {
	if err == ErrNotFound {
		return "not found"
	}
	return err.Error()
}

// Lookup reads a secret reference.
func (r *Resolver) Lookup(ctx context.Context, ref string) (string, error) {
	switch {
	case strings.HasPrefix(ref, "env:"):
		name := strings.TrimPrefix(ref, "env:")
		v, ok := r.Getenv(name)
		if !ok || v == "" {
			return "", fmt.Errorf("$%s is unset: %w", name, ErrNotFound)
		}
		return v, nil
	case strings.HasPrefix(ref, "keychain:"):
		svc, acct, err := splitKeychain(ref)
		if err != nil {
			return "", err
		}
		if r.Store == nil {
			return "", errors.New("this system has no credential store hoist can use")
		}
		return r.Store.Get(ctx, svc, acct)
	case strings.HasPrefix(ref, "pass://"):
		out, err := r.Run(ctx, "", "pass-cli", "item", "view", ref)
		if err != nil {
			var ee *exec.Error
			if errors.As(err, &ee) {
				return "", errors.New("pass-cli is not installed")
			}
			return "", fmt.Errorf("pass-cli: %w", err)
		}
		v := strings.TrimSuffix(strings.TrimSuffix(out, "\n"), "\r")
		if v == "" {
			return "", ErrNotFound
		}
		return v, nil
	default:
		return "", fmt.Errorf("unsupported secret reference %q", ref)
	}
}

// Save writes a secret to the credential store under a keychain: reference.
// It never reaches disk any other way.
func (r *Resolver) Save(ctx context.Context, ref, value string) error {
	svc, acct, err := splitKeychain(ref)
	if err != nil {
		return err
	}
	if strings.ContainsAny(value, "\n\r") {
		return errors.New("cannot store a secret containing a newline")
	}
	if r.Store == nil {
		return errors.New("this system has no credential store hoist can use")
	}
	return r.Store.Set(ctx, svc, acct, value)
}

func splitKeychain(ref string) (svc, acct string, err error) {
	s := strings.TrimPrefix(ref, "keychain:")
	svc, acct, ok := strings.Cut(s, "/")
	if !ok || svc == "" || acct == "" {
		return "", "", fmt.Errorf("keychain reference %q must look like keychain:<service>/<account>", ref)
	}
	return svc, acct, nil
}

func quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}
