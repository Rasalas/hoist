package app

import (
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/remote"
	"github.com/rasalas/hoist/internal/snapshot"
	"github.com/rasalas/hoist/internal/task"
)

// Output receives what a use case has to show, as one stream of events.
// A presenter renders them for its audience: inline on a terminal, plain
// lines, JSON or porcelain. Use cases never format for an audience.
type Output interface {
	Emit(Event)
}

// Event is one thing a use case reports.
type Event interface{ event() }

// Tone says what a note means; the presenter picks glyph and color.
type Tone int

const (
	ToneMuted Tone = iota
	ToneText
	ToneOK
	ToneWarn
	ToneBad
	ToneInfo // muted, with the info glyph
)

// Note is a line of a card. Its text segments are joined with the theme's separator.
type Note struct {
	Tone Tone
	Text []string
}

func note(t Tone, segs ...string) Note { return Note{Tone: t, Text: segs} }
func muted(segs ...string) Note        { return note(ToneMuted, segs...) }
func textNote(segs ...string) Note     { return note(ToneText, segs...) }
func okNote(segs ...string) Note       { return note(ToneOK, segs...) }
func warnNote(segs ...string) Note     { return note(ToneWarn, segs...) }
func badNote(segs ...string) Note      { return note(ToneBad, segs...) }
func infoNote(segs ...string) Note     { return note(ToneInfo, segs...) }

// Header starts a command's output: "hoist push   project · target".
type Header struct {
	Command string
	Context []string
}

// Busy shows what is running: a spinner line on a terminal. Elsewhere only
// counted progress shows, as an occasional line on stderr.
type Busy struct {
	Text     string
	Detail   []string // appended after two spaces, joined with the separator
	Ellipsis bool
	// Done of Total steps ("120 of 812"); Total 0 counts nothing.
	Done, Total int
}

// Idle ends the Busy line.
type Idle struct{}

// Warn is a warning. Without Now it belongs to the next target card (or
// stderr where there are no cards); with Now it is printed at once.
type Warn struct {
	Text string
	Now  bool
}

// Info is a remark. Without Now it belongs to the next target card;
// with Now it is a muted line of output.
type Info struct {
	Text string
	Now  bool
}

// Pass is a line that reports success ("✓ wrote …").
type Pass struct{ Text string }

// Fail reports a failure on stderr, followed by plain lines of explanation.
// Without Text only the lines are printed.
type Fail struct {
	Text  string
	Lines []string
}

// Line is a line of output (stderr with --json, where stdout holds the document).
type Line struct {
	Text  string
	Muted bool
}

// Remark is a muted line for people only (dropped with --json). With Gap
// an empty line follows, as after a card.
type Remark struct {
	Text string
	Gap  bool
}

// CommandLine shows a command that hoist demo runs for the person, and what
// to look for.
type CommandLine struct{ Text, About string }

// Target describes the server a command works on.
type Target struct {
	Live   bool
	Env    string // LIVE, STAGING, DEV
	Name   string
	URL    string
	Source string // config file
}

// TargetCard says where a command goes: badge, name, URL, then status.
type TargetCard struct {
	Target Target
	Status []Note
}

// Change is the change symbol of a plan row.
type Change int

const (
	Added Change = iota
	Modified
	Renamed
	Removed
)

// File is one row of a plan.
type File struct {
	Path    string
	OldPath string
	Change  Change
	Add     int
	Del     int
	Lines   bool // Add and Del are known; otherwise the size is shown
	Size    int64
	Include bool
	Drift   string
	Off     bool
	CaseOf  string // a delete that goes with the case-only rename to this path
	Risky   string // the pattern that makes an upload risky
	// Overlay marks a row added because the marker records the path as
	// uploaded uncommitted (ADR 036); such a delete is selected only on its own row.
	Overlay bool
	// Gone marks an ignored copy the current commit no longer has (ADR 055);
	// it too is selected only on its own row.
	Gone bool
	// Pulled marks a file hoist pull merged with the server's change (ADR 045).
	Pulled bool
	// Kept marks one where hoist pull --ours kept the local version instead.
	Kept bool
	// LineEndings marks an upload that changes only line endings (ADR 054).
	LineEndings bool
	// Conflict is the line of the first unresolved conflict block, 0 without one (ADR 058).
	Conflict int
}

// Plan is a plan card.
type Plan struct {
	Title      string
	Meta       []string
	Summary    bool // append the count and size of the files that take part to Meta
	Files      []File
	Deletes    []File
	DeleteNote string
	Notes      []Note
	Diff       string // a unified diff shown below the rows (hoist edit)
	Empty      string
	Flat       bool
	// Release is the release section of a release target's plan.
	Release *ReleaseInfo
}

// ReleaseInfo describes the release a plan builds or switches to (ADR 039).
type ReleaseInfo struct {
	ID       string
	Current  string // the live release, "" before the first
	Partial  bool   // the live release plus the listed files
	Rollback bool   // switches back to ID
	Shared   []string
	Build    []TaskRow
	Before   []TaskRow
	After    []TaskRow
}

// TaskRow is a task in a plan card.
type TaskRow struct {
	Name        string
	Destructive bool // may change the database
}

// PlanCard prints a plan.
type PlanCard struct {
	Plan Plan
	// Asks: the Interactor's Review of this plan follows. A presenter whose
	// review shows the plan itself leaves the card to it (ADR 056).
	Asks bool
}

// MessageKind is the bar color of a result card.
type MessageKind int

const (
	MessageOK MessageKind = iota
	MessageFail
	MessageWarn
	MessagePlan
)

// Message is a card that reports a result. Title segments are joined with the separator.
type Message struct {
	Kind  MessageKind
	Title []string
	Notes []Note
}

// Diff prints a unified diff below a card.
type Diff struct{ Text string }

// RunStart, RunStep and RunEnd report a run of the engine.
type RunStart struct {
	Items []deploy.Item
	Temp  bool
	// Release is the release a release run builds or switches to.
	Release string
}

// TaskStart, TaskOutput and TaskEnd report a task of a hook (ADR 037).
// Output is redacted.
type TaskStart struct {
	Index, Total int
	Spec         task.Spec
}

type TaskOutput struct {
	Spec task.Spec
	Line string
}

type TaskEnd struct {
	Index, Total int
	Result       task.Result
	// KeepOutput keeps the output on screen after a success (hoist task run).
	KeepOutput bool
}

type RunStep struct{ Event deploy.Event }

type RunEnd struct{}

// CopyProgress reports a snapshot being copied (hoist backup).
type CopyProgress struct{ Progress snapshot.Progress }

// Listing is a remote directory (hoist ls).
type Listing struct{ Entries []remote.Entry }

// Report carries the result document of a command: written as JSON with
// --json, as tab-separated lines with --porcelain, ignored otherwise.
type Report struct{ Doc any }

func (Header) event()       {}
func (Busy) event()         {}
func (Idle) event()         {}
func (Warn) event()         {}
func (CommandLine) event()  {}
func (Info) event()         {}
func (Pass) event()         {}
func (Fail) event()         {}
func (Line) event()         {}
func (Remark) event()       {}
func (TargetCard) event()   {}
func (PlanCard) event()     {}
func (Message) event()      {}
func (Diff) event()         {}
func (RunStart) event()     {}
func (RunStep) event()      {}
func (RunEnd) event()       {}
func (TaskStart) event()    {}
func (TaskOutput) event()   {}
func (TaskEnd) event()      {}
func (CopyProgress) event() {}
func (Listing) event()      {}
func (Report) event()       {}
