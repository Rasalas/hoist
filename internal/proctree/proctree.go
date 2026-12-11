// Package proctree starts a command so that it can be ended together with
// every process it starts: a process group on Unix, a job object that kills
// its processes when it closes on Windows (ADR 050).
package proctree
