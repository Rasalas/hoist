# 008. Stay on Bubble Tea, Lip Gloss and Bubbles v1

**Status:** Accepted

## Context

Charm has published v2 under `charm.land/*/v2` and marks `github.com/charmbracelet/bubbles` v1 as deprecated. DESIGN.md is written against the v1 API (`lipgloss.AdaptiveColor`, `bubbles/progress` options).

## Decision

hoist uses bubbletea v1.3, lipgloss v1.1 and bubbles v0.21. All styling lives in `internal/ui/theme`, so a later migration touches that package and the inline programs in `internal/ui/tui` (ADR 018).

## Consequences

`go get` prints a deprecation notice for bubbles. Migrating to v2 is a contained follow-up.
