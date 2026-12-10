package secret

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/zalando/go-keyring"
)

// Store is the operating system's credential store, where keychain:
// references live: the macOS Keychain, the Windows Credential Manager or
// the Secret Service (GNOME Keyring, KWallet) on Linux (ADR 002).
type Store interface {
	// Get returns ErrNotFound for a missing item; any other error means the
	// store cannot be used (no Secret Service on a headless Linux).
	Get(ctx context.Context, service, account string) (string, error)
	Set(ctx context.Context, service, account, value string) error
}

// StoreName names this system's credential store for people.
func StoreName() string { return storeName(runtime.GOOS) }

func storeName(goos string) string {
	switch goos {
	case "darwin":
		return "macOS Keychain"
	case "windows":
		return "Windows Credential Manager"
	case "linux", "freebsd", "openbsd", "netbsd", "dragonfly":
		return "Secret Service"
	}
	return "credential store"
}

// PlatformStore is this system's credential store; nil where hoist knows none.
func PlatformStore() Store {
	switch runtime.GOOS {
	case "darwin":
		return Keychain{Run: ExecRunner}
	case "windows", "linux", "freebsd", "openbsd", "netbsd", "dragonfly":
		return osKeyring{}
	}
	return nil
}

// Keychain is the macOS Keychain through security(1). Secrets go to
// `security -i` on stdin, never on a command line.
type Keychain struct{ Run Runner }

// keychainNotFound is the exit code of `security find-generic-password` for a missing item.
const keychainNotFound = 44

func (k Keychain) Get(ctx context.Context, svc, acct string) (string, error) {
	out, err := k.Run(ctx, "", "security", "find-generic-password", "-s", svc, "-a", acct, "-w")
	if err != nil {
		var ee *ExitError
		if errors.As(err, &ee) && ee.Code == keychainNotFound {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("security: %w", err)
	}
	return strings.TrimSuffix(out, "\n"), nil
}

func (k Keychain) Set(ctx context.Context, svc, acct, value string) error {
	cmd := fmt.Sprintf("add-generic-password -U -s %s -a %s -l %s -w %s\n",
		quote(svc), quote(acct), quote("hoist: "+acct), quote(value))
	if _, err := k.Run(ctx, cmd, "security", "-i"); err != nil {
		return fmt.Errorf("security: %w", err)
	}
	return nil
}

// osKeyring is the Windows Credential Manager or the Secret Service over
// D-Bus, both without cgo (go-keyring).
type osKeyring struct{}

func (osKeyring) Get(ctx context.Context, svc, acct string) (string, error) {
	type result struct {
		v   string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := keyring.Get(svc, acct)
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		if errors.Is(r.err, keyring.ErrNotFound) {
			return "", ErrNotFound
		}
		if r.err != nil {
			return "", fmt.Errorf("%s unavailable: %w", StoreName(), r.err)
		}
		return r.v, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (osKeyring) Set(ctx context.Context, svc, acct, value string) error {
	ch := make(chan error, 1)
	go func() { ch <- keyring.Set(svc, acct, value) }()
	select {
	case err := <-ch:
		if err != nil {
			return fmt.Errorf("%s: %w", StoreName(), err)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
