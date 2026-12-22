package errs

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Error is lore's one error type: a registered Code plus text for people.
//
// Why it exists: every surface (CLI, REST, later MCP) prints the same object
// for the same failure, so the code, exit and HTTP status come from the code
// table and never from the surface.
//
// Invariant: Message and Hint never contain a secret or a sensitive value;
// they are printed verbatim to terminals, logs and HTTP clients.
type Error struct {
	Code    Code
	Message string
	// Hint is one line telling a person what to do next; may be empty.
	Hint string
	// Cause is the wrapped lower-level error, kept for errors.Is/As chains;
	// it is not part of the JSON shape (it may hold paths or driver text).
	Cause error
	// Retryable marks this failure as one that the same (or the Next)
	// command can get past without a fix by a person. It is ORed with the
	// class default (coordination and needs_confirmation are retryable), so
	// a caller can only add retryability, never hide it.
	Retryable bool
	// NeedsPerson marks a failure a person should answer or act on; for an
	// agent it means "ask your human", never "you are refused". ORed with
	// the class default (needs_confirmation).
	NeedsPerson bool
	// Next is the command that moves things forward, ready to run; nil
	// when there is none.
	Next *Next
	// Question is the exact question to put to the person; set only for
	// E_NEEDS_CONFIRM.
	Question string
	// DocURL points at the page explaining the code; may be empty.
	DocURL string
	// Findings are the masked secret findings an E_NEEDS_CONFIRM of
	// secrets.on_detect ask is about (SECRETS 2.5); empty otherwise.
	// Invariant: Masked is the masked preview, never the value.
	Findings []Finding
	// Details is the structured list behind a refusal that a script needs
	// whole (the text names only the first few): today the hand changes a
	// `lore sync` held (devco:D-1067). nil for every other error.
	Details *Details
	// Written marks a failure that came AFTER the rows were durably
	// written (the cache or the audit record failed behind them). A hook
	// that recodes the error (the disk-full one) keeps Message and Hint:
	// they say the row is stored and not to rerun, and a generic "nothing
	// was changed" would make the retry store a duplicate (devco:U-7).
	// Not part of the JSON shape.
	Written bool
	// KeepOnWrap marks a failure whose code, message and hint must reach
	// the person even when a caller wraps it as E_INTERNAL: a git lock
	// file in the way (adapters/gitlock, bug hunt H-311) failed deep in a
	// write whose callers wrap every git error as E_INTERNAL "git: commit
	// the batch", so the person never read which file was in the way.
	// Wrap(Internal, msg, err) over such an err keeps its Code, Hint and
	// Retryable and puts msg in front of its Message. Not part of the
	// JSON shape.
	KeepOnWrap bool
}

// Finding is one masked secret finding of an E_NEEDS_CONFIRM answer
// (SECRETS 2.5): where it is and which rule fired, never the value or a
// vault entry name. A surface shows these in its choice menu (2.1).
type Finding struct {
	N      int    `json:"n"`
	Rule   string `json:"rule"`
	Field  string `json:"field"`
	Line   int    `json:"line"`
	Masked string `json:"masked"`
}

// Details is the `details` object of the --json error contract: the full
// list a refusal is about, so a held sync still hands a script every item
// it held although it exits non-zero (owner decision 15, devco:D-1067: a
// hold exits like every other hold, and its list moved here from the
// success envelope). Keys are only added, never renamed (OQ5).
type Details struct {
	// HandHeld are the row files changed by hand in a store clone that a
	// `lore sync` held: none was adopted, committed or pushed.
	HandHeld []HeldFile `json:"hand_held,omitempty"`
	// Leaks are the findings of a refused leak check (E_LEAK_BLOCKED), one
	// each, so a script reads what the message lists as text (devco:D-1180).
	Leaks []LeakFinding `json:"leaks,omitempty"`
}

// LeakFinding is one finding of a refused leak check. RowID and MatchHash
// are what `lore leaks allow --note <row_id> --match-hash <match_hash>`
// takes; Allow is that whole command, with the reason left to write. A
// finding no allow can clear has no MatchHash and no Allow.
type LeakFinding struct {
	// Where is the place as the refusal prints it ("commit docs/a.md");
	// File the path from the repo top ("" for a commit message or a PR
	// body) and Line its 1-based line (0: the whole file).
	Where string `json:"where"`
	File  string `json:"file,omitempty"`
	Line  int    `json:"line,omitempty"`
	Rule  string `json:"rule"`
	RowID string `json:"row_id,omitempty"`
	// Store is the store that holds the row.
	Store string `json:"store,omitempty"`
	Words int    `json:"words,omitempty"`
	// MatchHash is a pointer so that a finding without one says so.
	MatchHash *uint32 `json:"match_hash,omitempty"`
	// Phrase is the matched run of words, only with --explain and never in
	// CI (a CI log may be the client's to read).
	Phrase string `json:"phrase,omitempty"`
	Detail string `json:"detail"`
	Allow  string `json:"allow,omitempty"`
}

// HeldFile is one row file changed by hand in a store clone that a run held
// (devco:D-1062): `lore sync --accept-hand` adopts it, `lore sync
// --drop-hand` puts the file back. It lives here, not in ops/sync, because
// the error envelope carries it and model/errs imports no noun.
type HeldFile struct {
	// Clone is the store clone's folder and Path the file inside it.
	Clone string `json:"clone"`
	Path  string `json:"path"`
	Table string `json:"table"`
	ID    string `json:"id"`
	// Change is "edited" or "deleted"; Fields are an edit's changed
	// fields (none for a file lore cannot read as a row).
	Change string   `json:"change"`
	Fields []string `json:"fields,omitempty"`
	// Own is true for a row the person (or an agent of theirs) wrote.
	Own bool `json:"own"`
}

// Next is the `next` object of the --json error contract (CLI_REFERENCE
// 1.4): a command plus its arguments, never a shell string, so an agent can
// run it without quoting mistakes.
//
// AddArgsOneOf is the other shape (SECRETS 2.5): flag sets the caller adds
// to its OWN command, one set per choice, when lore cannot name the command
// (it never repeats the caller's text). A Next with only AddArgsOneOf
// carries no command or args keys; one with a Command keeps both keys as
// before (only added, never renamed: OQ5).
type Next struct {
	Command      string     `json:"command"`
	Args         []string   `json:"args"`
	AddArgsOneOf [][]string `json:"add_args_one_of,omitempty"`
}

// MarshalJSON keeps command and args on every Next that names a command and
// drops them from an add-args-only Next (no empty "command": "" to run).
func (n Next) MarshalJSON() ([]byte, error) {
	if n.Command == "" && len(n.AddArgsOneOf) > 0 {
		return json.Marshal(struct {
			AddArgsOneOf [][]string `json:"add_args_one_of"`
		}{n.AddArgsOneOf})
	}
	type plain Next // no MarshalJSON: no recursion
	return json.Marshal(plain(n))
}

// New builds an Error. It does not check that code is registered: DefOf
// falls back to the generic class for an unknown code, and a test walks
// every constant of this package.
func New(code Code, msg string) *Error { return &Error{Code: code, Message: msg} }

// Prefix puts what (the command, flag or field) in front of the reason of
// err and keeps err's code, hint and other fields: for a lore Error the
// result's Message is what + ": " + its Message. Wrap(CodeOf(err), what,
// err) instead prints only what, because the surfaces show Message and
// Hint and never Cause, so "actor edit --timezone" reached the user with
// no reason. Use Prefix where the inner Message is meant for the same
// reader (a validation refusal); keep Wrap where the inner text must stay
// hidden (a question that would repeat free text). A non-lore err is
// Wrap(CodeOf(err), what, err): its text stays a hidden cause.
func Prefix(what string, err error) *Error {
	var e *Error
	if !errors.As(err, &e) {
		return Wrap(CodeOf(err), what, err)
	}
	c := *e
	if c.Message == "" {
		c.Message = what
	} else {
		c.Message = what + ": " + e.Message
	}
	return &c
}

// Wrap builds an Error that keeps cause in the chain. Wrapped as
// Internal, a cause marked KeepOnWrap keeps its code and hint (see the
// field).
func Wrap(code Code, msg string, cause error) *Error {
	if code == Internal {
		if k := keptOf(cause); k != nil {
			return &Error{Code: k.Code, Message: msg + ": " + k.Message, Hint: k.Hint, Retryable: k.Retryable, Cause: cause, KeepOnWrap: true}
		}
	}
	return &Error{Code: code, Message: msg, Cause: cause}
}

// keptOf is the first Error marked KeepOnWrap in err's chain, joined
// errors included (a write joins its failure with its undo's), or nil.
func keptOf(err error) *Error {
	if err == nil {
		return nil
	}
	if e, ok := err.(*Error); ok && e.KeepOnWrap {
		return e
	}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return keptOf(u.Unwrap())
	case interface{ Unwrap() []error }:
		for _, inner := range u.Unwrap() {
			if k := keptOf(inner); k != nil {
				return k
			}
		}
	}
	return nil
}

// HintOr joins a needs-person hint's first way (a person runs the command)
// to the other way out it offers (an admin's policy change, registering
// an agent): "<a person runs it …>; or <the other way>". A surface that
// knows more about the caller replaces the first part and keeps the rest
// (surface/cli OutsideTool, devco D-1042).
const HintOr = "; or "

// WithHint returns a copy of e with the hint set, so a shared sentinel is
// never mutated.
func (e *Error) WithHint(hint string) *Error {
	c := *e
	c.Hint = hint
	return &c
}

// WithNext returns a copy of e with the next command set.
func (e *Error) WithNext(command string, args ...string) *Error {
	c := *e
	c.Next = &Next{Command: command, Args: append([]string(nil), args...)}
	return &c
}

// WithAddArgs returns a copy of e whose next is the flag sets the caller
// re-runs its own command with, one set per choice (SECRETS 2.5).
func (e *Error) WithAddArgs(sets ...[]string) *Error {
	c := *e
	cp := make([][]string, len(sets))
	for i, s := range sets {
		cp[i] = append([]string(nil), s...)
	}
	c.Next = &Next{AddArgsOneOf: cp}
	return &c
}

// WithFindings returns a copy of e carrying the masked findings (SECRETS
// 2.5). The caller guarantees each Masked is masked.
func (e *Error) WithFindings(fs []Finding) *Error {
	c := *e
	c.Findings = append([]Finding(nil), fs...)
	return &c
}

// WithDetails returns a copy of e carrying d, the full list a refusal is
// about (devco:D-1067); a nil d clears it.
func (e *Error) WithDetails(d *Details) *Error {
	c := *e
	if d != nil {
		cp := *d
		cp.HandHeld = append([]HeldFile(nil), d.HandHeld...)
		d = &cp
	}
	c.Details = d
	return &c
}

// WithQuestion returns a copy of e with the question for the person set
// (E_NEEDS_CONFIRM only, by convention; not enforced so a test can probe it).
func (e *Error) WithQuestion(q string) *Error {
	c := *e
	c.Question = q
	return &c
}

// Error renders "[E_CODE] message: cause".
func (e *Error) Error() string {
	// A message that already carries its cause's text (Wrap(c, "x: "+
	// err.Error(), err), so the CLI line names the reason) prints it once,
	// not "x: reason: reason".
	if e.Cause != nil && !strings.Contains(e.Message, e.Cause.Error()) {
		return fmt.Sprintf("[%s] %s: %s", e.Code, e.Message, e.Cause.Error())
	}
	return fmt.Sprintf("[%s] %s", e.Code, e.Message)
}

// Unwrap exposes Cause to errors.Is and errors.As.
func (e *Error) Unwrap() error { return e.Cause }

// Is matches another *Error by code alone, so errors.Is(err, store.ErrStale)
// holds for any E_STALE error whatever its message.
func (e *Error) Is(target error) bool {
	var t *Error
	if !errors.As(target, &t) {
		return false
	}
	return t.Code == e.Code
}

// Def returns the registry entry of e's code (generic for an unknown code).
func (e *Error) Def() Def { return DefOf(e.Code) }

// CodeOf returns the code of the first *Error in err's chain, Internal for
// any other non-nil error, and "" for nil. Surfaces use it to pick the exit
// status of errors that did not come from lore code (fail closed: unknown
// failures are internal errors, never success).
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return Internal
}

// WrittenOf returns the first *Error in err's chain marked Written (the
// rows are stored, the failure came after them), or nil: a hook that
// recodes an error keeps that one's Message and Hint (devco:U-7).
func WrittenOf(err error) *Error {
	for err != nil {
		if e, ok := err.(*Error); ok && e.Written {
			return e
		}
		err = errors.Unwrap(err)
	}
	return nil
}

// Has reports whether err's chain holds an *Error with code.
func Has(err error, code Code) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// Envelope is the JSON error object of spec 9.4 (the CLI's --json error and
// every REST error body). Field names are a stable contract: only added,
// never renamed.
type Envelope struct {
	Error Body `json:"error"`
}

// Body is the inner object of Envelope.
//
// Field set and names follow CLI_REFERENCE 1.4 (decision OQ5): fields are
// only ever added, never renamed or removed.
type Body struct {
	Code        Code   `json:"code"`
	Message     string `json:"message"`
	Hint        string `json:"hint,omitempty"`
	Exit        int    `json:"exit"`
	Class       Class  `json:"class"`
	Retryable   bool   `json:"retryable"`
	NeedsPerson bool   `json:"needs_person"`
	Next        *Next  `json:"next,omitempty"`
	Question    string `json:"question,omitempty"`
	DocURL      string `json:"doc_url,omitempty"`
	// Findings: the masked secret findings of an on_detect ask answer
	// (SECRETS 2.5); omitted otherwise.
	Findings []Finding `json:"findings,omitempty"`
	// Details: the full list a refusal is about (the hand changes a sync
	// held, devco:D-1067); omitted otherwise.
	Details *Details `json:"details,omitempty"`
}

// classRetryable is the retryable default per class: coordination failures
// (contention, offline) and confirmations clear on a rerun without a fix.
func classRetryable(c Class) bool {
	return c == ClassCoordination || c == ClassNeedsConfirmation
}

// classNeedsPerson is the needs_person default per class: a confirmation
// always needs a person's answer.
func classNeedsPerson(c Class) bool { return c == ClassNeedsConfirmation }

// EnvelopeOf builds the JSON shape for any error: an *Error in the chain
// gives its own fields, anything else becomes E_INTERNAL with the message
// "internal error". Cause is never printed (it may hold paths or driver
// text): a caller that adds context to a lore error uses Prefix, which
// keeps the inner message and hint, not Wrap(CodeOf(err), msg, err), which
// would hide them (INTEG-QUESTIONS-2, guarded by internal/layers
// TestNoHiddenReason).
func EnvelopeOf(err error) Envelope {
	var e *Error
	if !errors.As(err, &e) {
		e = Wrap(Internal, "internal error", err)
	}
	d := e.Def()
	return Envelope{Error: Body{
		Code: e.Code, Message: e.Message, Hint: hintOf(e), Exit: d.Exit, Class: d.Class,
		Retryable:   e.Retryable || classRetryable(d.Class),
		NeedsPerson: e.NeedsPerson || classNeedsPerson(d.Class),
		Next:        e.Next, Question: e.Question, DocURL: e.DocURL, Findings: e.Findings,
		Details: e.Details,
	}}
}

// nextHintPrefix starts the hint made from a next command.
const nextHintPrefix = "run "

// hintOf is e's hint line. An error that names its next command but no
// hint gets "run <command>" as its hint: the text form prints only the
// hint, so without it a person saw no line saying what to do (the machine
// sweep found `lore setup show` printing none; setup apply, repair, plan
// and use refusals carry only a next command too).
func hintOf(e *Error) string {
	if e.Hint != "" || e.Next == nil || e.Next.Command == "" {
		return e.Hint
	}
	return nextHintPrefix + strings.Join(append([]string{e.Next.Command}, e.Next.Args...), " ")
}
