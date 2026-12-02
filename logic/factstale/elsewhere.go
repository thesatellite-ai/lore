package factstale

// elsewhere.go — checking a row's evidence when the command runs outside
// the code repo the row is about (bug hunt H-327, devco:D-1064). The
// row's store folder names the repo it is linked to; the machine knows
// the clones of that repo lore ran in:
//
//	one clone      ─▶ Checker on it; the stale note names the clone
//	several clones ─▶ no guess (they can sit at different commits):
//	                  Unchecked names them and the flag that picks one
//	none           ─▶ nothing said, as before

import "strings"

// EvidenceRepoFlag is the flag of ask and search that names the clone to
// check fact_evidence against.
const EvidenceRepoFlag = "--evidence-repo"

// SeveralLead starts the Unchecked line of a row whose linked code repo
// has several clones on this machine.
const SeveralLead = "evidence not checked"

// Elsewhere is how one store folder's rows are checked by a command that
// does not run in their code repo. The zero value says nothing (no clone
// of the linked repo is known here).
type Elsewhere struct {
	// Checker asks git in Clone; nil when no clone or several are known.
	Checker *Checker
	// Clone is the work tree the evidence is checked in.
	Clone string
	// Remote is the linked repo's remote as the store folder names it.
	Remote string
	// Clones are the known clones when there are several (Checker is nil).
	Clones []string
}

// Note is v's stale mark naming the clone it was checked in, "" when
// fresh: `stale: evidence changed since 2026-11-02 (billing/refund.go),
// checked in /home/alice/code/platform`.
func (e Elsewhere) Note(v Verdict) string {
	n := v.Note()
	if n == "" || e.Clone == "" {
		return n
	}
	return n + ", checked in " + e.Clone
}

// Unchecked is why the folder's rows were not checked, "" unless several
// clones are known: it names each and the flag that picks one.
func (e Elsewhere) Unchecked() string {
	if e.Checker != nil || len(e.Clones) < 2 {
		return ""
	}
	of := ""
	if e.Remote != "" {
		of = " of " + e.Remote
	}
	return SeveralLead + ": several clones" + of + " are known on this machine and may be at different commits (" +
		strings.Join(e.Clones, ", ") + "); run again with " + EvidenceRepoFlag + " <one of these paths>"
}
