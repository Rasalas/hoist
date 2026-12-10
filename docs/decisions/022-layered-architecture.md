# 022. Layers: cmd, app, deploy, meta, remote

**Status:** Accepted; the jobs of `cmd/` and `internal/app` are refined by [028](028-use-cases-and-presenters.md)

## Context

`cmd/` had become the application layer. It resolved bases, ran inspect and execute, guarded rollbacks and printed every audience's output, all through about 35 package variables that the tests reset by hand. `internal/remote` imported `internal/config`, its client methods took no context, and `remote.Reconnecting` swapped its client under a mutex while the forwarded methods read it without one. Server-side `.hoist/` rules lived in six packages.

## Decision

The packages have these jobs, and each imports only the ones listed after it:

- `cmd/`: Cobra commands, flags, exit codes, and the choice of Interactor and output for a run (ADR 026).
- `internal/app`: use cases and the state they need, without Cobra, Lip Gloss or package variables: the Runtime, confirmation, the plan store.
- `internal/deploy`: plans, inspection, the gate and the engine (ADR 024), backups and verify.
- `internal/meta`: everything hoist keeps in the server's `.hoist/` folder (ADR 023).
- `internal/remote`: transports only. A target reaches it as a `remote.Endpoint` value and new sessions come from a `remote.Dialer`. `config.Target.Endpoint()` builds the Endpoint, so `remote` no longer imports `config`.

Every `remote.Client` method takes a `context.Context` and checks it before it starts. A transfer that has already started is not interrupted, because the two-phase engine must be able to finish its cleanup. `remote.Reconnecting` forwards every method under its lock and redials with the caller's context; only reads are retried after a lost connection.

## Consequences

Transports can be tested and replaced without config, and new deploy strategies (SSH release folders, ZIP + PHP) will sit next to the engine instead of inside `cmd/push.go`. Cancelling a context stops hoist between remote calls, not in the middle of one; a hung transfer still ends only at the connection timeout.
