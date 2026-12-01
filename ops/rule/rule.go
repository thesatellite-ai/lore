// Package rule defines the `rule` noun's operations (hard constraints:
// must / should / may), layer L5: add, list, show, edit, archive,
// unarchive, delete and search, with v0.1.17's flag spellings, --json
// envelope and human output. The row work is shared with decision and
// hotfix in ops/internal/knowledge.
package rule

import (
	"context"
	"errors"
	"fmt"
	"github.com/thesatellite-ai/lore/ops/internal/addkey"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/thesatellite-ai/lore/ops/internal/auditrec"
	"github.com/thesatellite-ai/lore/ops/internal/bulk"
	"github.com/thesatellite-ai/lore/ops/internal/morehits"
	"github.com/thesatellite-ai/lore/ops/internal/textcut"
	"github.com/thesatellite-ai/lore/ops/internal/wheredel"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/contextfit"
	"github.com/thesatellite-ai/lore/logic/refpoint"
	"github.com/thesatellite-ai/lore/logic/trust"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/ops/internal/expand"
	"github.com/thesatellite-ai/lore/ops/internal/fromfile"
	"github.com/thesatellite-ai/lore/ops/internal/metalist"
	"github.com/thesatellite-ai/lore/ops/internal/trashline"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/op"
	kn "github.com/thesatellite-ai/lore/ops/internal/knowledge"
	"github.com/thesatellite-ai/lore/ops/internal/knscope"
	"github.com/thesatellite-ai/lore/ops/internal/metashow"
	"github.com/thesatellite-ai/lore/ops/internal/sourceref"
	"github.com/thesatellite-ai/lore/ops/profilestore"
	opsscope "github.com/thesatellite-ai/lore/ops/scope"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Operation names (rule.add → `lore rule add`, POST /v1/rules).
const (
	Noun        = "rule"
	OpAdd       = "rule.add"
	OpList      = "rule.list"
	OpShow      = "rule.show"
	OpEdit      = "rule.edit"
	OpArchive   = "rule.archive"
	OpUnarchive = "rule.unarchive"
	OpDelete    = "rule.delete"
	OpSearch    = "rule.search"
	// OpApprove is a person's approval of a rule an agent wrote
	// (devco:S-15): its trust_score goes from trust.Agent to trust.Default.
	OpApprove = "rule.approve"
)

// Envelope kinds (v0.1.17 constants.KindRule*).
const (
	KindList   = "rule.list"
	KindShow   = "rule.show"
	KindSearch = "rule.search"
)

// SchemaVersion is v0.1.17's envelope schema_version.
const SchemaVersion = 1

// Rule fields.
const (
	fieldActivation = "activation"
	fieldGlobs      = "globs"
	fieldApplies    = "applies_to_description"
	fieldSeverity   = "severity"
)

// noun is the rules table.
var noun = kn.Noun{Name: Noun, Table: schema.TableRules, Prefix: ids.PrefixRule}

// Ops returns every rule operation bound to env, for op.NewRegistry.
func Ops(env kn.Env) []op.Entry {
	o := ops{env: env}
	return []op.Entry{
		op.Define(op.Spec{
			Name: OpAdd, Summary: "Add a new rule (a hard constraint: must / should / may)",
			Permission: op.PermWrite, Access: op.AccessWrite, Errors: kn.WriteErrors,
			Confirm:  op.ConfirmRule{MayAsk: true},
			Examples: []op.Example{{Title: "add a rule", CLI: `lore rule add --body "Never log tokens" --severity must`, Want: "rul_"}},
		}, o.add),
		op.Define(op.Spec{
			Name: OpList, Summary: "List rules (archived ones too with --archived)",
			Permission: op.PermRead, Access: op.AccessRead, Errors: kn.ReadErrors,
			Examples: []op.Example{{Title: "list as JSON", CLI: "lore rule list --json", Want: `"data"`}},
		}, o.list),
		op.Define(op.Spec{
			Name: OpShow, Summary: "Show rule details",
			Examples:   []op.Example{{Title: "show one as JSON", CLI: "lore rule show --id rul_<id> --json", Want: `"data"`}},
			Permission: op.PermRead, Access: op.AccessRead, Errors: expand.RevealErrors(kn.ReadErrors), Confirm: expand.RevealConfirm,
		}, o.showExpand),
		op.Define(op.Spec{
			Name: OpEdit, Summary: "Edit rule fields (only the flags given change)",
			Examples:   []op.Example{{Title: "change the body", CLI: `lore rule edit --id rul_<id> --body "the new text"`, Want: "rul_"}},
			Permission: op.PermWrite, Access: op.AccessWrite, Errors: kn.WriteErrors,
			Confirm: op.ConfirmRule{MayAsk: true},
		}, o.edit),
		op.Define(op.Spec{
			Name: OpArchive, Summary: "Archive a rule (hidden from list, render and search; kept)",
			Examples: []op.Example{{Title: "archive one", CLI: "lore rule archive --id rul_<id>", Want: "archived"},
				{Title: "archive many as one batch (check first with --dry-run)", CLI: "lore rule archive --where 'created_at<2026-01-01' --dry-run", Want: "would archive"}},
			Permission: op.PermWrite, Access: op.AccessWrite, Errors: kn.WriteErrors,
		}, o.archive),
		op.Define(op.Spec{
			Name: OpUnarchive, Summary: "Bring an archived rule back",
			Examples:   []op.Example{{Title: "bring it back", CLI: "lore rule unarchive --id rul_<id>", Want: "unarchived"}},
			Permission: op.PermWrite, Access: op.AccessWrite, Errors: kn.WriteErrors,
		}, o.unarchive),
		op.Define(op.Spec{
			Name: OpDelete, Summary: "Delete a rule (it goes to the trash; lore trash restore brings it back)",
			Examples:   []op.Example{{Title: "delete without a terminal", CLI: "lore rule delete --id rul_<id> --yes", Want: "rul_"}},
			Permission: op.PermWrite, Access: op.AccessWrite, Errors: kn.DeleteErrors(),
			Confirm: op.ConfirmRule{MayAsk: true}, // asked in delete: --where --dry-run never asks, FA-LTASK-2
		}, o.delete),
		op.Define(op.Spec{
			Name: OpSearch, Summary: "Full-text search over rules of every attached store",
			Examples:   []op.Example{{Title: "search as JSON", CLI: `lore rule search --query "retry" --json`, Want: `"data"`}},
			Permission: op.PermRead, Access: op.AccessRead, Errors: kn.SearchErrors,
		}, o.search),
		op.Define(op.Spec{
			Name: OpApprove, Summary: "Approve a rule an agent wrote (a person only): its trust goes from 0.25 to 0.50 and LORE.md stops marking it agent-written",
			Examples: []op.Example{{Title: "approve an agent's rule", CLI: "lore rule approve --id rul_<id>", Want: "approved"},
				{Title: "approve several at once (all or nothing)", CLI: "lore rule approve --id rul_<a>,rul_<b>", Want: "approved"},
				{Title: "approve every id listed in a file, one per line", CLI: "lore rule approve --ids-from ids.txt", Want: "approved"}},
			Permission: op.PermWrite, Access: op.AccessWrite, Errors: kn.WriteErrors,
		}, o.approve),
	}
}

// AddIn is the input of rule.add.
type AddIn struct {
	// MetaFlags: --meta, --meta-json, --meta-stdin (engine binds them, R13).
	engine.MetaFlags
	// --source-ref, shared by every add that keeps a source_ref (D-425).
	sourceref.Flag
	// --key: a retry with the same key adds nothing (D-439, addkey).
	addkey.Retry
	// LiveFlags: --live / --no-live (engine binds them, PENDING-60).
	engine.LiveFlags

	Body       string   `json:"body,omitempty" flag:"body" desc:"body (required)" ui:"widget=markdown"`
	Text       string   `json:"text,omitempty" arg:"0" argof:"body" desc:"the rule text, instead of --body"`
	Summary    string   `json:"summary,omitempty" flag:"summary" desc:"one-line short form used when the full text does not fit LORE.md (up to 200 characters)"`
	Severity   string   `json:"severity,omitempty" flag:"severity" desc:"must | should | may (default must)"`
	Activation string   `json:"activation,omitempty" flag:"activation" desc:"always | glob | semantic | manual (default always)"`
	Globs      string   `json:"globs,omitempty" flag:"globs" desc:"JSON array of glob patterns (when activation=glob)"`
	AppliesTo  string   `json:"applies_to_description,omitempty" flag:"applies-to" desc:"when activation=semantic: words describing where the rule applies (lore context matches them)"`
	Source     string   `json:"source,omitempty" flag:"source" desc:"source_kind (default manual)"`
	Supersedes string   `json:"supersedes,omitempty" flag:"supersedes" desc:"rule_id (rul_*) this entry replaces"`
	NoMeta     bool     `json:"no_meta,omitempty" flag:"no-meta" desc:"with --supersedes: do not copy the replaced row's metadata"`
	To         string   `json:"to,omitempty" flag:"to" alias:"store" desc:"shared:write-to"`
	Repo       string   `json:"repo,omitempty" flag:"repo" desc:"scope to a specific repo (mount_name or rep_id)"`
	Project    string   `json:"project,omitempty" flag:"project" desc:"override project (id or name)"`
	Tags       []string `json:"tags,omitempty" flag:"tag" desc:"tag name (repeatable; the tag must exist)"`
	Scope      string   `json:"scope,omitempty" flag:"scope" desc:"where it attaches: global | project | repo | dir:<path> (default: today's project/repo)"`
	Overrides  string   `json:"overrides,omitempty" flag:"overrides" desc:"rule_id (rul_*) of a wider scope this rule replaces here"`
}

// AddOut is the output of rule.add.
type AddOut struct {
	ID       string       `json:"id"`
	Store    string       `json:"store"`
	Scope    string       `json:"scope"`
	Severity string       `json:"severity"`
	Warnings []kn.Warning `json:"warnings,omitempty"`
	// CarriedMeta is how many metadata keys --supersedes copied (3.19).
	CarriedMeta int `json:"carried_meta,omitempty"`
	// label is the store's `_label` for the add line (kn.Label; "" for
	// the repo): v0.1.17 printed route.Label, "[northwind/acme]".
	// Existing is true when --key found the row a previous run added
	// (nothing written).
	Existing bool `json:"existing,omitempty"`
	label    string
}

// Text prints v0.1.17's add lines: "✓ <id> <label>", the label left out
// (no trailing space) for the repo, whose label is empty.
func (o AddOut) Text() string {
	return fmt.Sprintf("✓ %s\n  scope: [%s] severity: %s\n", strings.TrimSpace(o.ID+" "+o.label), o.Scope, o.Severity) + carriedLine(o.CarriedMeta) + kn.WarnText(o.Warnings) + kn.ExistingLine(o.Existing)
}

// carriedLine is the "carried over N keys" note of a --supersedes add.
func carriedLine(n int) string { return metalist.Carry{Count: n}.Line() }

// WriteOut is the output of edit, archive, unarchive and delete.
type WriteOut struct {
	ID       string       `json:"id"`
	Store    string       `json:"store"`
	Warnings []kn.Warning `json:"warnings,omitempty"`
	// Rows are the rows a delete --where matched, each with its store.
	Rows []wheredel.Row `json:"rows,omitempty"`
	// done is the verb of the human line ("updated", "archived", …).
	done string
	// trashed marks a delete: the line says where the row went (DQ8).
	trashed bool
	// bulk is the whole text of a delete --where (its batch line).
	bulk string
}

// Text prints v0.1.17's "✓ <id> <verb>"; a delete prints the trash line
// with its restore hint (DQ8, DELETION 3.1).
func (o WriteOut) Text() string {
	if o.bulk != "" {
		return o.bulk
	}
	if o.trashed {
		return trashline.Moved(o.ID, o.ID)
	}
	return "✓ " + o.ID + " " + o.done + "\n" + kn.WarnText(o.Warnings)
}

// ListIn is the input of rule.list.
type ListIn struct {
	Repo       string   `json:"repo,omitempty" flag:"repo" desc:"scope to a specific repo (mount_name or rep_id)"`
	NoInherit  bool     `json:"no_inherit,omitempty" flag:"no-inherit" desc:"strict scope: --repo only, no master inheritance"`
	MasterOnly bool     `json:"master_only,omitempty" flag:"master-only" desc:"only master-scoped rows (repo_id IS NULL)"`
	AllRepos   bool     `json:"all_repos,omitempty" flag:"all-repos" desc:"list across every repo (ignore --repo)"`
	All        bool     `json:"all,omitempty" flag:"all" desc:"every row: every repo's and the archived ones (the default list says how many it hides)"`
	Project    string   `json:"project,omitempty" flag:"project" desc:"override project (id or name)"`
	Tags       []string `json:"tags,omitempty" flag:"tag" desc:"only rules with this tag (repeatable: all must match)"`
	Store      string   `json:"store,omitempty" flag:"store" alias:"to" desc:"only rules of this store and its folders, <store>/<folder> (default every attached store)"`
	// MetaFlags: --meta / --place / --sort meta.<key> (METADATA 3.7).
	kn.MetaFlags
	// --limit / --page: the shared paging flags of every list (op.PageFlags, T-4).
	op.PageFlags
}

// ListOut is v0.1.17's list envelope.
type ListOut struct {
	SchemaVersion int      `json:"schema_version"`
	Kind          string   `json:"kind"`
	Count         int      `json:"count,omitempty"`
	Data          []Record `json:"data"`
	// Notes are the metadata filter's lines (unknown key, skipped, not
	// checked; METADATA 3.7, 3.13), printed after the rows.
	Notes []string `json:"notes,omitempty"`
}

// Text prints one line per rule, or "(no rules)".
func (o ListOut) Text() string { return o.rowsText() + kn.NotesText(o.Notes) }

// rowsText is the v0.1.17 lines.
func (o ListOut) rowsText() string {
	if len(o.Data) == 0 {
		return "(no rules)\n"
	}
	// The repo's rules first, then each rule of another store (v0.1.17's
	// order), every one in the same layout with the store label last.
	var b, ext strings.Builder
	for _, r := range o.Data {
		w := &b
		if r.Label != "" {
			w = &ext
		}
		badge := ""
		if !r.ArchivedAt.IsZero() {
			badge = " [archived]"
		}
		if r.NeedsApproval {
			badge += " [" + trust.ReviewLabel + "]"
		}
		fmt.Fprintf(w, "%s [%s/%s] %s%s%s\n", r.ID, r.Severity, r.Activation, kn.Cut(textcut.OneLine(r.Body), kn.ListCut), badge, kn.LabelSuffix(r.Label))
	}
	return b.String() + ext.String()
}

// Record is one rule in v0.1.17's --json form (ent Rule JSON: same keys,
// same order; nillable columns omitted when unset). Store is the v0.1.17
// `_source` key of a row from another store.
type Record struct {
	ID                   string          `json:"id,omitempty"`
	CreatedAt            time.Time       `json:"created_at,omitempty"`
	UpdatedAt            time.Time       `json:"updated_at,omitempty"`
	TrustScore           float64         `json:"trust_score,omitempty"`
	Confidence           float64         `json:"confidence,omitempty"`
	LastValidatedAt      time.Time       `json:"last_validated_at,omitempty,omitzero"`
	ArchivedAt           time.Time       `json:"archived_at,omitempty,omitzero"`
	SourceKind           string          `json:"source_kind,omitempty"`
	SourceRef            string          `json:"source_ref,omitempty"`
	ProjectID            string          `json:"project_id,omitempty"`
	RepoID               string          `json:"repo_id,omitempty"`
	Body                 string          `json:"body,omitempty"`
	Activation           string          `json:"activation,omitempty"`
	Globs                string          `json:"globs,omitempty"`
	AppliesToDescription string          `json:"applies_to_description,omitempty"`
	Severity             string          `json:"severity,omitempty"`
	SupersededByID       string          `json:"superseded_by_id,omitempty"`
	ScopeID              string          `json:"scope_id,omitempty"`
	OverridesID          string          `json:"overrides_id,omitempty"`
	CreatedByActorID     string          `json:"created_by_actor_id,omitempty"`
	TagIDs               []string        `json:"tag_ids,omitempty"`
	Store                store.SourceRef `json:"_source,omitempty,omitzero"`
	// Label is v0.1.17's `_label`: "[<store label>]" (opsmemory.Label).
	Label string `json:"_label,omitempty"`
	// Meta / MetaMasked are the row's metadata by name, sensitive values
	// masked (MQ13, METADATA 3.17/3.20; absent when the row has none, so
	// v0.1.17's bytes stay for such rows).
	Meta       map[string]string `json:"meta,omitempty"`
	MetaMasked []string          `json:"meta_masked,omitempty"`
	// CreatedBy / UpdatedBy are the row envelope's writers (INTEG-AUDIT-1,
	// auditrec), last so the v0.1.17 keys keep their order.
	CreatedBy string `json:"created_by,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
	// NeedsApproval: an agent wrote or rewrote the rule and no person
	// approved it yet (trust_score below trust.Default, devco:S-15).
	NeedsApproval bool `json:"needs_approval,omitempty"`
}

// IDIn is the input of the operations that take one rule id.
type IDIn struct {
	ID      string `json:"id" arg:"0" desc:"the rule id (rul_…)"`
	Project string `json:"project,omitempty" flag:"project" desc:"accepted for v0.1.17 scripts; the id already names its project"`
}

// ArchiveIn is the input of rule.archive: one id, or --where for many as
// one batch (bug hunt G-7).
type ArchiveIn struct {
	ID      string `json:"id,omitempty" arg:"0" desc:"the rule id (rul_…); leave out with --where"`
	Project string `json:"project,omitempty" flag:"project" desc:"accepted for v0.1.17 scripts; the id already names its project"`
	wheredel.ArchiveFlags
}

// DeleteIn is the input of rule.delete.
type DeleteIn struct {
	ID      string `json:"id,omitempty" arg:"0" desc:"the rule id (rul_…); leave out with --where"`
	Project string `json:"project,omitempty" flag:"project" desc:"accepted for v0.1.17 scripts; the id already names its project"`
	// Where / DryRun are the bulk delete (DELETION 3.2, FA-LTASK-2): every
	// matching row in one bat_ batch, always asked (ops/internal/wheredel).
	Where  []string `json:"where,omitempty" flag:"where" desc:"bulk delete: every rule matching this filter (field=value, field:a,b, created_at<2026-06-01; repeatable, all must match)"`
	DryRun bool     `json:"dry_run,omitempty" flag:"dry-run" desc:"with --where: list what would be deleted, write nothing"`
	Reason string   `json:"reason,omitempty" flag:"reason" desc:"why it is deleted (stored as deleted_reason; required when policy delete.require_reason is true)"`
	// PurgeFlags: --purge / --confirm (engine binds them, P3-DEL-1).
	op.PurgeFlags
}

// ShowOut is v0.1.17's show envelope.
type ShowOut struct {
	SchemaVersion int    `json:"schema_version"`
	Kind          string `json:"kind"`
	Data          Record `json:"data"`
	// Expanded / Refs are --expand's additions (SECRETS 12: "--json adds
	// expanded and refs"); empty without --expand.
	Expanded map[string]string `json:"expanded,omitempty"`
	Refs     []refpoint.Used   `json:"refs,omitempty"`
	// Revealed, Forced and Warning: --reveal (SECRETS 2.7, SQ10).
	Revealed int    `json:"revealed,omitempty"`
	Forced   bool   `json:"forced,omitempty"`
	Warning  string `json:"warning,omitempty"`
}

// Text prints v0.1.17's show block.
func (o ShowOut) baseText() string {
	review := ""
	if o.Data.NeedsApproval {
		review = fmt.Sprintf("  review:     %s (a person runs lore rule approve --id %s)\n", trust.ReviewLabel, o.Data.ID)
	}
	// the store label after the id: which store/folder holds the row (devco D-553)
	return fmt.Sprintf("%s%s\n  severity:   %s\n  activation: %s\n%s\n%s\n", o.Data.ID, kn.LabelSuffix(o.Data.Label), o.Data.Severity, o.Data.Activation, review, o.Data.Body)
}

// EditIn is the input of rule.edit; an empty flag leaves its field.
type EditIn struct {
	// MetaFlags: --meta, --meta-json, --meta-stdin (engine binds them, R13).
	engine.MetaFlags
	// LiveFlags: --live / --no-live (engine binds them, PENDING-60).
	engine.LiveFlags

	ID           string   `json:"id" arg:"0" desc:"the rule id (rul_…)"`
	Body         string   `json:"body,omitempty" flag:"body" desc:"new body" ui:"widget=markdown"`
	Severity     string   `json:"severity,omitempty" flag:"severity" desc:"must | should | may"`
	Activation   string   `json:"activation,omitempty" flag:"activation" desc:"always | glob | semantic | manual"`
	Globs        string   `json:"globs,omitempty" flag:"globs" desc:"JSON array of glob patterns"`
	AppliesTo    string   `json:"applies_to_description,omitempty" flag:"applies-to" desc:"words describing where a semantic rule applies"`
	Summary      string   `json:"summary,omitempty" flag:"summary" desc:"one-line short form used when the full text does not fit LORE.md (up to 200 characters)"`
	SourceRef    string   `json:"source_ref,omitempty" flag:"source-ref" desc:"new source-ref"`
	RebindRepo   string   `json:"rebind_repo,omitempty" flag:"rebind-repo" desc:"move this row to repo <mount> (rebinds repo_id)"`
	RebindMaster bool     `json:"rebind_master,omitempty" flag:"rebind-master" desc:"move this row to master scope (clears repo_id)"`
	Tags         []string `json:"tags,omitempty" flag:"tag" desc:"add this tag (repeatable; the tag must exist)"`
	Untags       []string `json:"untags,omitempty" flag:"untag" desc:"remove this tag (repeatable)"`
	Project      string   `json:"project,omitempty" flag:"project" desc:"accepted for v0.1.17 scripts; the id already names its project"`
	Scope        string   `json:"scope,omitempty" flag:"scope" desc:"move to another scope: project | repo | dir:<path>"`
	Overrides    string   `json:"overrides,omitempty" flag:"overrides" desc:"rule_id (rul_*) of a wider scope this rule replaces here (none = clear)"`
}

// SearchIn is the input of rule.search.
type SearchIn struct {
	Query           string   `json:"query" arg:"0" desc:"full-text query: words, \"exact phrase\", prefix*, AND / OR / NOT"`
	Columns         []string `json:"columns,omitempty" flag:"column" desc:"restrict MATCH to these full-text fields (repeatable)"`
	Repo            string   `json:"repo,omitempty" flag:"repo" desc:"scope to a specific repo (mount_name or rep_id)"`
	NoInherit       bool     `json:"no_inherit,omitempty" flag:"no-inherit" desc:"strict scope: --repo only, no master inheritance"`
	MasterOnly      bool     `json:"master_only,omitempty" flag:"master-only" desc:"only master-scoped rows (repo_id IS NULL)"`
	AllRepos        bool     `json:"all_repos,omitempty" flag:"all-repos" desc:"search across every repo (ignore --repo)"`
	Project         string   `json:"project,omitempty" flag:"project" desc:"override project (id or name)"`
	Limit           int      `json:"limit,omitempty" flag:"limit" min:"1" desc:"max hits to return (default 20)"`
	IncludeArchived bool     `json:"include_archived,omitempty" flag:"include-archived" desc:"include archived rows"`
	Store           string   `json:"store,omitempty" flag:"store" alias:"to" desc:"only rules of this store and its folders, <store>/<folder> (default every attached store)"`
}

// SearchOut is v0.1.17's search envelope (data is null when nothing
// matched, as v0.1.17 printed it).
type SearchOut struct {
	SchemaVersion int         `json:"schema_version"`
	Kind          string      `json:"kind"`
	Query         string      `json:"query"`
	Count         int         `json:"count"`
	Data          []SearchHit `json:"data"`
	// More says the hits are cut at --limit: more rows in scope match
	// (devco D-770; ten listed of fifty read as the whole answer).
	More bool `json:"more,omitempty" desc:"more rows match than are listed; raise --limit to list more"`
}

// Text prints one line per hit, or "(no matches)".
func (o SearchOut) Text() string {
	if len(o.Data) == 0 {
		return "(no matches)\n"
	}
	var b strings.Builder
	for _, h := range o.Data {
		fmt.Fprintf(&b, "%s [%s] %s\n", h.ID, h.Row.Severity, kn.Cut(h.Row.Body, kn.SearchCut))
	}
	b.WriteString(morehits.Line(o.More, len(o.Data)))
	return b.String()
}

// SearchHit is one v0.1.17 rule search hit.
type SearchHit struct {
	ID      string          `json:"id"`
	Score   float64         `json:"score"`
	Snippet string          `json:"snippet,omitempty"`
	Row     HitRow          `json:"row"`
	Store   store.SourceRef `json:"_source,omitempty,omitzero"`
	// Label is v0.1.17's `_label`: "[<store label>]" (opsmemory.Label).
	Label string `json:"_label,omitempty"`
	// Meta / MetaMasked are the row's metadata by name, sensitive values
	// masked (MQ13, METADATA 3.17/3.20; absent when the row has none, so
	// v0.1.17's bytes stay for such rows).
	Meta       map[string]string `json:"meta,omitempty"`
	MetaMasked []string          `json:"meta_masked,omitempty"`
}

// HitRow is the row map v0.1.17 printed (keys sorted, as json.Marshal of
// a map sorted them).
type HitRow struct {
	Activation string `json:"activation"`
	Body       string `json:"body"`
	Severity   string `json:"severity"`
	SourceKind string `json:"source_kind"`
}

// ops binds the run functions to one Env.
type ops struct{ env kn.Env }

// add creates one rule.
func (o ops) add(ctx context.Context, in AddIn) (AddOut, error) {
	body, err := kn.Body(noun, in.Body, in.Text)
	if err != nil {
		return AddOut{}, err
	}
	sev := kn.Or(in.Severity, schema.RuleSeverityMust)
	act := kn.Or(in.Activation, schema.RuleActivationAlways)
	if err = check(sev, act); err != nil {
		return AddOut{}, err
	}
	// INTEG-KNOWLEDGE-6: a glob rule with no globs matches no file, so it
	// would never reach a context; refuse it at add.
	if act == schema.RuleActivationGlob && strings.TrimSpace(in.Globs) == "" {
		return AddOut{}, errs.New(errs.InvalidInput, "rule: --activation glob needs the files it applies to").
			WithHint(`pass --globs, for example --globs '["src/**/*.go"]'`)
	}
	summary, err := checkSummary(in.Summary)
	if err != nil {
		return AddOut{}, err
	}
	var existed bool
	c := kn.Create{
		Key: in.Key, Existed: &existed,
		To: in.To, Project: in.Project, Repo: in.Repo, Supersedes: in.Supersedes, Tags: in.Tags,
		Meta: in.MetaFlags, NoMeta: in.NoMeta,
		Texts: map[string]string{
			kn.FieldBody: body, fieldSeverity: sev, fieldActivation: act, fieldGlobs: in.Globs, fieldApplies: in.AppliesTo, schema.FieldSummary: summary,
			kn.FieldSourceKind: in.Source, kn.FieldSourceRef: in.SourceRef,
		},
	}
	// 6.2.3 / D10: --scope picks the store, repo and folder; --overrides
	// names the wider rule this one replaces in its scope.
	if err := opsscope.RefuseLive(in.Scope, in.Live, in.NoLive); err != nil {
		return AddOut{}, err
	}
	if callerIsAgent(ctx) {
		c.Trust = trust.Agent // devco:S-15: waits for a person's lore rule approve
	}
	scopeLabel, sw, err := knscope.ForAdd(ctx, o.env, noun, in.Scope, in.Overrides, &c)
	if err != nil {
		return AddOut{}, err
	}
	src, w, carried, err := kn.Add(ctx, o.env, noun, c)
	if err != nil {
		return AddOut{}, err
	}
	return AddOut{Existing: existed, ID: w.Row.ID.String(), Store: string(src), CarriedMeta: carried, Scope: kn.Or(scopeLabel, kn.ScopeLabel(in.Repo)), Severity: sev, Warnings: append(kn.Warnings(w), sw...), label: kn.Label(kn.LabelerOf(o.env), src)}, nil
}

// list returns the rules in scope.
func (o ops) list(ctx context.Context, in ListIn) (ListOut, error) {
	ctx = in.Deleted(ctx, noun.Table) // DELETION 3.2: --include-deleted / --deleted-only
	if in.All {
		in.Archived = true // --all: the metadata narrowing keeps them too
	}
	keep, err := kn.HasTags(ctx, o.env, in.Tags)
	if err != nil {
		return ListOut{}, err
	}
	items, hid, err := kn.List(ctx, o.env, noun, kn.Scope{Repo: in.Repo, NoInherit: in.NoInherit, MasterOnly: in.MasterOnly, AllRepos: in.AllRepos, Project: in.Project, All: in.All},
		in.Archived, store.Source(in.Store), keep)
	if err != nil {
		return ListOut{}, err
	}
	items, notes, err := kn.Narrow(ctx, o.env, items, in.MetaFlags)
	if err != nil {
		return ListOut{}, err
	}
	out := ListOut{SchemaVersion: SchemaVersion, Kind: KindList, Data: []Record{}, Notes: kn.WithHidden(notes, hid)}
	for _, it := range items {
		out.Data = append(out.Data, withMeta(ctx, o.env, recordOf(kn.LabelerOf(o.env), it.Source, it.Row), it.Row))
	}
	out.Count = len(out.Data)
	return out, nil
}

// show returns one rule.
func (o ops) show(ctx context.Context, in IDIn) (ShowOut, error) {
	it, err := kn.Show(ctx, o.env, noun, in.ID)
	if err != nil {
		return ShowOut{}, err
	}
	return ShowOut{SchemaVersion: SchemaVersion, Kind: KindShow, Data: withMeta(ctx, o.env, recordOf(kn.LabelerOf(o.env), it.Source, it.Row), it.Row)}, nil
}

// edit patches the given fields.
func (o ops) edit(ctx context.Context, in EditIn) (WriteOut, error) {
	if err := check(in.Severity, in.Activation); err != nil {
		return WriteOut{}, err
	}
	summary, err := checkSummary(in.Summary)
	if err != nil {
		return WriteOut{}, err
	}
	if in.Severity != "" && in.Severity != schema.RuleSeverityMust {
		if err = o.guardCompanyMust(ctx, in.ID, "lower the severity of a company must rule", "lore rule edit --id "+in.ID+" --severity "+in.Severity); err != nil {
			return WriteOut{}, err
		}
	}
	e := kn.Edit{
		Texts: map[string]string{
			kn.FieldBody: in.Body, fieldSeverity: in.Severity, fieldActivation: in.Activation, fieldGlobs: in.Globs, fieldApplies: in.AppliesTo, kn.FieldSourceRef: in.SourceRef, schema.FieldSummary: summary,
		},
		RebindRepo: in.RebindRepo, RebindMaster: in.RebindMaster, Tags: in.Tags, Untags: in.Untags,
		Hint: "give at least one of --body, --severity, --activation, --globs, --applies-to, --source-ref, --summary, --scope, --overrides, --rebind-repo, --rebind-master, --tag, --untag",
	}
	if callerIsAgent(ctx) && in.changesMeaning() {
		// devco:S-15: an agent that rewrites a rule (a person's too) puts it
		// back in review; tags, source-ref and moves do not change what it
		// says, and neither does an edit that only deletes text (#226).
		keep, kerr := o.onlyRemoves(ctx, in)
		if kerr != nil {
			return WriteOut{}, kerr
		}
		if !keep {
			e.Trust = trust.Agent
		}
	}
	plan, err := knscope.ForEdit(ctx, o.env, noun, in.ID, in.Scope, in.Overrides, &e)
	if err != nil {
		return WriteOut{}, err
	}
	src, w, err := plan.Run(ctx, o.env, noun, in.ID, func() (store.Source, engine.Written, error) { return kn.Apply(ctx, o.env, noun, in.ID, e) })
	if err != nil {
		return WriteOut{}, err
	}
	return WriteOut{ID: w.Row.ID.String(), Store: string(src), Warnings: append(kn.Warnings(w), plan.Warnings...), done: "updated"}, nil
}

// archive sets archived_at.
func (o ops) archive(ctx context.Context, in ArchiveIn) (WriteOut, error) {
	bulkForm, err := wheredel.ArchiveForm(noun.Name, in.ID, in.Where, in.DryRun)
	if err != nil {
		return WriteOut{}, err
	}
	if bulkForm {
		res, werr := wheredel.Archive(ctx, o.env, wheredel.Spec{Noun: noun.Name, Table: noun.Table, Guard: wheredel.CompanyGuard(o.env, noun.Name, "archive", in.Where, keepMember)}, in.Where, in.DryRun, kn.Now(o.env))
		if werr != nil {
			return WriteOut{}, werr
		}
		return WriteOut{ID: res.Batch, Store: res.Store, Rows: res.Rows, bulk: res.Human}, nil
	}
	if err = o.guardCompanyMust(ctx, in.ID, "archive a company must rule", "lore rule archive --id "+in.ID); err != nil {
		return WriteOut{}, err
	}
	return o.stamp(ctx, in.ID, kn.Now(o.env), "archived")
}

// unarchive clears archived_at.
func (o ops) unarchive(ctx context.Context, in IDIn) (WriteOut, error) {
	return o.stamp(ctx, in.ID, value.Null{}, "unarchived")
}

// stamp sets archived_at to v.
func (o ops) stamp(ctx context.Context, id string, v value.Value, done string) (WriteOut, error) {
	src, w, err := kn.Stamp(ctx, o.env, noun, id, kn.FieldArchivedAt, v)
	if err != nil {
		return WriteOut{}, err
	}
	return WriteOut{ID: w.Row.ID.String(), Store: string(src), Warnings: kn.Warnings(w), done: done}, nil
}

// delete writes the rule's tombstone.
func (o ops) delete(ctx context.Context, in DeleteIn) (WriteOut, error) {
	ctx = engine.WithDeleteReason(ctx, in.Reason) // DELETION 2.1 --reason; E_REASON_REQUIRED under delete.require_reason
	bulkForm, err := wheredel.Form(noun.Name, in.ID, in.Where, in.DryRun)
	if err != nil {
		return WriteOut{}, err
	}
	if bulkForm {
		res, werr := wheredel.Run(ctx, o.env, wheredel.Spec{Noun: noun.Name, Table: noun.Table, Guard: wheredel.CompanyGuard(o.env, noun.Name, "delete", in.Where, keepMember)}, in.Where, in.DryRun)
		if werr != nil {
			return WriteOut{}, werr
		}
		return WriteOut{ID: res.Batch, Store: res.Store, Rows: res.Rows, bulk: res.Human}, nil
	}
	// the one-row form asks as the engine did under Confirm Always (FA-DEL-1)
	// a bad id is E_INVALID_ID and a missing row E_NOT_FOUND before any question
	if _, err = kn.DeleteQuestion(ctx, o.env, noun, in.ID); err != nil {
		return WriteOut{}, err
	}
	if err = o.guardCompanyMust(ctx, in.ID, "delete a company must rule", "lore rule delete --id "+in.ID+" --yes"); err != nil {
		return WriteOut{}, err
	}
	id, err := noun.ID(in.ID)
	if err != nil {
		return WriteOut{}, err
	}
	if err = bulk.Ask(ctx, "rule delete "+id.String()+"?"); err != nil {
		return WriteOut{}, err
	}
	src, w, err := kn.Delete(ctx, o.env, noun, in.ID)
	if err != nil {
		return WriteOut{}, err
	}
	return WriteOut{ID: w.Row.ID.String(), Store: string(src), trashed: true}, nil
}

// keepMember is the --where term that leaves every must rule out of a
// bulk form, the member's own way on when it matched company must rules
// (devco D-659).
const keepMember = fieldSeverity + ":" + schema.RuleSeverityShould + "," + schema.RuleSeverityMay

// guardCompanyMust refuses a member's change that takes a must rule of
// company ground (the org folder, a store root, every project folder of
// the company store: profilestore.CompanyGround) out of what every repo
// reading it is told: a lower severity, archive, delete (devco D-637,
// D-681). Only an admin of the org makes it, or in a team's own folder a
// member of that team (profilestore.RequireTeamOrAdminAt, devco D-1039);
// line is the command the admin runs. A should/may rule and a rewording
// pass. A bad or missing id passes: the op answers it.
func (o ops) guardCompanyMust(ctx context.Context, id, does, line string) error {
	it, err := kn.Show(ctx, o.env, noun, id)
	if err != nil || kn.Field(it.Row, fieldSeverity) != schema.RuleSeverityMust {
		return nil
	}
	return profilestore.RequireTeamOrAdminAt(ctx, o.env, it.Source, does, line)
}

// search runs the full-text search.
func (o ops) search(ctx context.Context, in SearchIn) (SearchOut, error) {
	found, more, err := kn.Search(ctx, o.env, noun, in.Query, in.Columns, in.Limit,
		kn.Scope{Repo: in.Repo, NoInherit: in.NoInherit, MasterOnly: in.MasterOnly, AllRepos: in.AllRepos, Project: in.Project, Store: in.Store}, in.IncludeArchived)
	if err != nil {
		return SearchOut{}, err
	}
	out := SearchOut{SchemaVersion: SchemaVersion, Kind: KindSearch, Query: in.Query, More: more}
	for _, f := range found {
		r := f.Row
		out.Data = append(out.Data, SearchHit{
			ID: r.ID.String(), Score: f.Hit.Score, Snippet: f.Hit.Snippet, Store: kn.SourceOf(kn.LabelerOf(o.env), f.Source), Label: kn.Label(kn.LabelerOf(o.env), f.Source),
			Row: HitRow{Activation: kn.Field(r, fieldActivation), Body: kn.Field(r, kn.FieldBody), Severity: kn.Field(r, fieldSeverity), SourceKind: kn.Field(r, kn.FieldSourceKind)},
		})
		hm := metashow.Row(ctx, o.env, r) // MQ13: metadata on every read
		out.Data[len(out.Data)-1].Meta, out.Data[len(out.Data)-1].MetaMasked = hm.Meta, hm.MetaMasked
	}
	out.Count = len(out.Data)
	return out, nil
}

// check refuses an unknown severity or activation ("" = not given).
func check(severity, activation string) error {
	if err := kn.OneOf(noun, "severity", severity, schema.RuleSeverities()); err != nil {
		return err
	}
	return kn.OneOf(noun, "activation", activation, schema.RuleActivations())
}

// recordOf is the v0.1.17 --json form of a rule row.
func recordOf(lab kn.Labeler, src store.Source, r row.Row) Record {
	return Record{NeedsApproval: !trust.Approved(scoreOf(r)),
		ID: r.ID.String(), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, CreatedBy: auditrec.Of(r).CreatedBy, UpdatedBy: auditrec.Of(r).UpdatedBy,
		TrustScore: kn.Number(r, kn.FieldTrust), Confidence: kn.Number(r, kn.FieldConfidence),
		LastValidatedAt: kn.Time(r, kn.FieldValidated), ArchivedAt: kn.Time(r, kn.FieldArchivedAt),
		SourceKind: kn.Field(r, kn.FieldSourceKind), SourceRef: kn.Field(r, kn.FieldSourceRef),
		ProjectID: kn.Field(r, kn.FieldProject), RepoID: kn.Field(r, kn.FieldRepo),
		Body: kn.Field(r, kn.FieldBody), Activation: kn.Field(r, fieldActivation), Globs: kn.Field(r, fieldGlobs),
		AppliesToDescription: kn.Field(r, fieldApplies), Severity: kn.Field(r, fieldSeverity),
		SupersededByID: kn.Field(r, kn.FieldSuperseded), ScopeID: kn.Field(r, schema.FieldScope), OverridesID: kn.Field(r, schema.FieldOverrides), CreatedByActorID: kn.CreatedBy(r),
		TagIDs: kn.TagsOf(r), Store: kn.SourceOf(lab, src), Label: kn.Label(lab, src),
	}
}

// checkSummary trims a --summary and refuses one longer than
// contextfit.MaxSummary characters (CONTEXT_BUDGET 6.4): the short form
// render uses when the full text does not fit LORE.md.
func checkSummary(s string) (string, error) {
	s = strings.TrimSpace(s)
	if n := utf8.RuneCountInString(s); n > contextfit.MaxSummary {
		return "", errs.New(errs.InvalidInput, fmt.Sprintf("%s: --summary is %d characters; the most is %d", Noun, n, contextfit.MaxSummary)).
			WithHint("keep it to one short line; the full text stays in the body")
	}
	return s, nil
}

// callerIsAgent reports whether a coding agent runs the operation (the
// engine's caller; false outside Run, so a direct call acts as a person).
func callerIsAgent(ctx context.Context) bool {
	c, ok := engine.CallerOf(ctx)
	return ok && c.Agent != ""
}

// changesMeaning reports whether the edit changes what the rule says or
// where it applies (the flags that put an agent's edit back in review).
func (in EditIn) changesMeaning() bool {
	return in.Body != "" || in.Severity != "" || in.Activation != "" || in.Globs != "" || in.AppliesTo != "" ||
		in.Summary != "" || in.Scope != "" || in.Overrides != ""
}

// onlyRemoves reports whether an agent's edit keeps the rule's approval
// (#226 item 2, devco:D-1044): the new body and summary only delete text
// of the current ones (trust.OnlyRemoves: no word added, reworded or
// reordered, no negation, limit or severity word deleted) and every other
// field that changes meaning is unchanged. A scope move or --overrides
// always goes back to review.
func (o ops) onlyRemoves(ctx context.Context, in EditIn) (bool, error) {
	if in.Scope != "" || in.Overrides != "" {
		return false, nil
	}
	it, err := kn.Show(ctx, o.env, noun, in.ID)
	if err != nil {
		return false, err
	}
	same := func(field, v string) bool { return v == "" || v == kn.Field(it.Row, field) }
	shorter := func(field, v string) bool { return v == "" || trust.OnlyRemoves(kn.Field(it.Row, field), v) }
	return shorter(kn.FieldBody, in.Body) && shorter(schema.FieldSummary, in.Summary) &&
		same(fieldSeverity, in.Severity) && same(fieldActivation, in.Activation) && same(fieldGlobs, in.Globs) && same(fieldApplies, in.AppliesTo), nil
}

// scoreOf is the row's trust_score; a row without the field reads as
// trust.Default (every rule written before devco:S-15 stays approved).
func scoreOf(r row.Row) float64 {
	if _, ok := r.Fields[kn.FieldTrust]; !ok {
		return trust.Default
	}
	return kn.Number(r, kn.FieldTrust)
}

// ApproveIn is the input of rule.approve: one id, several as a comma
// list, or a file of ids (#226 item 2: nine rules took nine calls).
type ApproveIn struct {
	ID      string `json:"id,omitempty" arg:"0" desc:"the rule id (rul_…); several as a comma-separated list (rul_a,rul_b)"`
	IDsFrom string `json:"ids_from,omitempty" flag:"ids-from" desc:"a file with one rule id per line (blank lines and # comments skipped); approved with the --id ones"`
	Project string `json:"project,omitempty" flag:"project" desc:"accepted for v0.1.17 scripts; the id already names its project"`
}

// ApproveOne is one rule's approval.
type ApproveOne struct {
	ID    string `json:"id,omitempty"`
	Store string `json:"store,omitempty"`
	// TrustBefore / TrustAfter are the rule's trust_score before and after.
	TrustBefore float64 `json:"trust_before,omitzero"`
	TrustAfter  float64 `json:"trust_after,omitzero"`
	// Already: the rule needed no approval; nothing was written.
	Already bool `json:"already,omitempty"`
}

// ApproveOut is the output of rule.approve: one id answers in the
// top-level fields as before; several list each in Rules (top level empty).
type ApproveOut struct {
	ID    string `json:"id,omitempty"`
	Store string `json:"store,omitempty"`
	// TrustBefore / TrustAfter are the rule's trust_score before and after.
	TrustBefore float64 `json:"trust_before,omitzero"`
	TrustAfter  float64 `json:"trust_after,omitzero"`
	// Already: the rule needed no approval; nothing was written.
	Already bool `json:"already,omitempty"`
	// Rules is one entry per rule when several ids were given.
	Rules []ApproveOne `json:"rules,omitempty"`
	// Approved counts the rules this call approved (several ids only).
	Approved int `json:"approved,omitempty"`
}

// Text is the approval line, or why nothing changed; one line per rule
// when several were given.
func (o ApproveOut) Text() string {
	if len(o.Rules) == 0 {
		return ApproveOne{ID: o.ID, Store: o.Store, TrustBefore: o.TrustBefore, TrustAfter: o.TrustAfter, Already: o.Already}.text()
	}
	var b strings.Builder
	for _, r := range o.Rules {
		if r.Already {
			fmt.Fprintf(&b, "✓ %s needs no approval (trust %.2f)\n", r.ID, r.TrustBefore)
		} else {
			fmt.Fprintf(&b, "✓ %s approved: trust %.2f → %.2f\n", r.ID, r.TrustBefore, r.TrustAfter)
		}
	}
	if o.Approved == 0 {
		fmt.Fprintf(&b, "none of the %d rules needed approval (only a rule an agent wrote or rewrote waits for one); nothing written\n", len(o.Rules))
		return b.String()
	}
	fmt.Fprintf(&b, "%d of %d rule(s) approved; LORE.md drops their review=%q marks at the next lore render (the commit hook runs it)\n", o.Approved, len(o.Rules), trust.ReviewLabel)
	return b.String()
}

// text is one rule's line.
func (o ApproveOne) text() string {
	if o.Already {
		return fmt.Sprintf("✓ %s needs no approval (trust %.2f; only a rule an agent wrote or rewrote waits for one)\n", o.ID, o.TrustBefore)
	}
	return fmt.Sprintf("✓ %s approved: trust %.2f → %.2f; LORE.md drops its review=%q mark at the next lore render (the commit hook runs it)\n", o.ID, o.TrustBefore, o.TrustAfter, trust.ReviewLabel)
}

// approve sets each named agent-written rule's trust_score to
// trust.Default. Only a person approves: an agent caller gets
// E_POLICY_DENIED that names who runs it, so an agent can never vouch for
// its own (or another agent's) rule. Several ids are all or nothing: every
// id is resolved and every write checked first, and one refusal lists
// each id that cannot be approved and why, with nothing written.
func (o ops) approve(ctx context.Context, in ApproveIn) (ApproveOut, error) {
	if c, ok := engine.CallerOf(ctx); ok && c.Agent != "" {
		e := errs.New(errs.PolicyDenied, "rule approve: only a person approves a rule; this looks like the agent "+fmt.Sprintf("%q", c.Agent)).
			WithHint("ask a person to run " + approveCommand(in) + " in their own terminal")
		e.NeedsPerson = true
		return ApproveOut{}, e
	}
	ids, err := approveIDs(in)
	if err != nil {
		return ApproveOut{}, err
	}
	v, err := value.Float(trust.Default)
	if err != nil {
		return ApproveOut{}, errs.Wrap(errs.Internal, "rule approve: trust score", err)
	}
	type pending struct {
		at  string
		it  kn.Item
		out ApproveOne
	}
	var todo []pending
	var problems []fromfile.Problem
	var first error // a single id answers with its own error, as before
	for _, id := range ids {
		it, serr := kn.Show(ctx, o.env, noun, id.raw)
		if serr != nil {
			problems, first = append(problems, problemOf(id.at, serr)), cmpErr(first, serr)
			continue
		}
		before := scoreOf(it.Row)
		one := ApproveOne{ID: it.Row.ID.String(), Store: string(it.Source), TrustBefore: before, TrustAfter: before, Already: trust.Approved(before)}
		if !one.Already {
			// The write each approval makes, checked and discarded, so a
			// store that refuses it refuses the whole call up front.
			sctx := engine.Staging(engine.WithCheckOnly(ctx))
			_, uerr := o.env.Update(sctx, engine.Ref{Store: it.Source, Table: noun.Table, ID: it.Row.ID}, map[string]value.Value{kn.FieldTrust: v})
			engine.Discard(sctx)
			if uerr != nil {
				problems, first = append(problems, problemOf(id.at, uerr)), cmpErr(first, uerr)
				continue
			}
		}
		todo = append(todo, pending{at: id.at, it: it, out: one})
	}
	if len(ids) > 1 && len(problems) > 0 {
		return ApproveOut{}, fromfile.Refuse("rule approve: "+strconv.Itoa(len(problems))+" of "+strconv.Itoa(len(ids))+" ids cannot be approved", "", problems, "").
			WithHint("fix or drop those ids and run " + approveCommand(in) + " again; nothing was approved")
	}
	if first != nil {
		return ApproveOut{}, first
	}
	// One staged write per store, committed together (a store's stage is
	// all or none); the check above already ran every write.
	byStore := map[store.Source]context.Context{}
	var order []store.Source
	for i, p := range todo {
		if p.out.Already {
			continue
		}
		sctx, ok := byStore[p.it.Source]
		if !ok {
			sctx = engine.Staging(store.WithCommitTitle(ctx, "rule approve: "+strconv.Itoa(len(todo))+" rule(s)"))
			byStore[p.it.Source], order = sctx, append(order, p.it.Source)
		}
		w, uerr := o.env.Update(sctx, engine.Ref{Store: p.it.Source, Table: noun.Table, ID: p.it.Row.ID}, map[string]value.Value{kn.FieldTrust: v})
		if uerr != nil {
			for _, c := range byStore {
				engine.Discard(c)
			}
			return ApproveOut{}, errs.Prefix("rule approve: "+p.at+" (nothing approved)", uerr)
		}
		todo[i].out.ID, todo[i].out.TrustAfter = w.Row.ID.String(), trust.Default
	}
	for n, src := range order {
		if _, cerr := engine.Commit(byStore[src]); cerr != nil {
			for _, rest := range order[n+1:] {
				engine.Discard(byStore[rest])
			}
			done := " (nothing approved)"
			if n > 0 {
				done = " (the rules in the stores before it are approved; run the same command again for the rest)"
			}
			return ApproveOut{}, errs.Prefix("rule approve: store "+string(src)+done, cerr)
		}
	}
	if len(todo) == 1 {
		one := todo[0].out
		return ApproveOut{ID: one.ID, Store: one.Store, TrustBefore: one.TrustBefore, TrustAfter: one.TrustAfter, Already: one.Already}, nil
	}
	out := ApproveOut{Rules: make([]ApproveOne, 0, len(todo))}
	for _, p := range todo {
		out.Rules = append(out.Rules, p.out)
		if !p.out.Already {
			out.Approved++
		}
	}
	return out, nil
}

// approveID is one id of a rule.approve call and where it came from
// ("rul_x" for --id, "line 3 of ids.txt" for --ids-from).
type approveID struct{ raw, at string }

// approveIDs is every id of in, --id's comma list first then the
// --ids-from file's lines, without blanks, # comments or repeats.
func approveIDs(in ApproveIn) ([]approveID, error) {
	var ids []approveID
	seen := map[string]bool{}
	add := func(raw, at string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || strings.HasPrefix(raw, "#") || seen[raw] {
			return
		}
		seen[raw] = true
		ids = append(ids, approveID{raw: raw, at: at})
	}
	for _, id := range strings.Split(in.ID, ",") {
		add(id, strings.TrimSpace(id))
	}
	if in.IDsFrom != "" {
		raw, err := os.ReadFile(filepath.Clean(in.IDsFrom)) // a path the person names (like task template --from-file)
		if err != nil {
			return nil, fromfile.Unreadable("rule approve --ids-from", in.IDsFrom, err).
				WithHint("check the path, then run lore rule approve --ids-from <file> again (one rule id per line)")
		}
		for n, line := range strings.Split(string(raw), "\n") {
			add(line, fromfile.Line(n+1)+" of "+filepath.Base(in.IDsFrom))
		}
	}
	if len(ids) == 0 {
		return nil, errs.New(errs.InvalidInput, "rule approve: give the rule id(s) to approve").
			WithHint("lore rule approve --id rul_<id>, several as lore rule approve --id rul_<a>,rul_<b>, or lore rule approve --ids-from <file> (one id per line)")
	}
	return ids, nil
}

// approveCommand is the command that approves what in names, for hints.
func approveCommand(in ApproveIn) string {
	cmd := "lore rule approve"
	if id := strings.TrimSpace(in.ID); id != "" {
		cmd += " --id " + id
	}
	if in.IDsFrom != "" {
		cmd += " --ids-from " + in.IDsFrom
	}
	return cmd
}

// cmpErr keeps the first error seen.
func cmpErr(first, err error) error {
	if first != nil {
		return first
	}
	return err
}

// problemOf is one id's refusal as a line of the combined report.
func problemOf(at string, err error) fromfile.Problem {
	p := fromfile.Problem{At: at, Reason: err.Error()}
	var e *errs.Error
	if errors.As(err, &e) {
		p.Reason, p.Code = e.Message, e.Code
	}
	return p
}
