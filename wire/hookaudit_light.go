package wire

// hookaudit_light.go — the audit record of a refused commit or push check
// (secret.hook_refused) without opening the stores (devco:D-1107, hunt
// H-371).
//
// Why: since H-370 a passing commit hook in a client repo answers from
// kept files and opens no store, but a refused one still opened every
// attached store (~1 s on a team store with a long history and many branch
// layers) only to write its audit line: engine.AuditSecret needs the
// opened engine for its sink and actor. The event names the repo, never a
// store, so it goes to the repo's audit sink alone (the routed sink sends
// a repo event nowhere else); that sink and the actor are built from the
// App's options here, exactly as the open builds them:
//
//	App already open, in a store's checkout,
//	an agent session to link, an actor
//	that does not resolve                 ─▶ App.AuditSecret, as before
//	otherwise                             ─▶ the same event, the same routed
//	                                         sink, no store opened

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/identity"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/store"
)

// secretAuditFunc records one secret.* audit event (App.AuditSecret's shape).
type secretAuditFunc func(ctx context.Context, action engine.Action, s engine.SecretAudit) error

// hookAuditRecorder is how a refused hook check records its audit events:
// without opening the stores when the record needs nothing they hold,
// else App.AuditSecret.
func (a *App) hookAuditRecorder(ctx context.Context) secretAuditFunc {
	a.mu.Lock()
	open := a.opened
	a.mu.Unlock()
	if open {
		return a.AuditSecret // the engine is there: its sink and actor cost nothing
	}
	if _, ok := storeHere(a.opts.RepoDir); ok {
		return a.AuditSecret // a store's checkout records through the store's own sink (openDetachedHere)
	}
	actor, who, err := actorOfOptions(ctx, a.opts)
	if err != nil {
		return a.AuditSecret // the open reports the identity error itself
	}
	if a.sessionMayLink(ctx, who) {
		// an agent's (or LORE_SESSION's) record links its session row,
		// which the machine store and the project row give
		return a.AuditSecret
	}
	repo := a.opts.Audit
	if repo == nil {
		top, rerr := git.RepoRoot(ctx, a.opts.RepoDir, a.opts.Home) // the root open's repo store has (st.repoTop)
		if rerr != nil {
			return a.AuditSecret
		}
		repo = &fileAudit{path: filepath.Join(top, filepath.FromSlash(AuditFile))}
	}
	// recordOnly hides the sink's session lookup: sessionMayLink found that
	// none applies, and the lookup's identity read opens the stores
	sink := newRoutedAudit(recordOnly{repo}, a.opts.Home, nil)
	return func(ctx context.Context, action engine.Action, s engine.SecretAudit) error {
		return recordSecretEvent(ctx, sink, action, actor, s)
	}
}

// recordOnly is an audit sink with only its Record: a routed sink over it
// asks no session (hookAuditRecorder decided none applies).
type recordOnly struct{ engine.AuditSink }

// recordSecretEvent is engine.AuditSecret's record for a caller outside an
// engine call (no op, no --yes of its own): the same event, the same
// errors.
func recordSecretEvent(ctx context.Context, sink engine.AuditSink, action engine.Action, actor ids.ID[ids.Actor], s engine.SecretAudit) error {
	if !slices.Contains(engine.SecretActions(), action) {
		return errs.New(errs.Internal, string(action)+" is not a secret audit action")
	}
	ev := engine.Event{Action: action, Store: store.SourceRepo, ID: s.Row, Actor: actor, Secret: s}
	if b, ok := engine.BatchOf(ctx); ok {
		ev.Batch = b
	}
	if err := sink.Record(ctx, ev); err != nil {
		if c := errs.CodeOf(err); c != "" && c != errs.Internal {
			return errs.Prefix("secret audit record", err)
		}
		return errs.Wrap(errs.Internal, "secret audit record failed", err)
	}
	return nil
}

// sessionMayLink reports whether a record of who in this process could
// carry a session link (App.CurrentSession finds one only for a detected
// agent, CI, or an explicit LORE_SESSION / tool binding). False only when
// none can apply, so a person's record skips the lookup, whose identity
// read opens the stores, and still records the same empty link.
func (a *App) sessionMayLink(ctx context.Context, who identity.Resolved) bool {
	if a.opts.Audit == nil {
		return false // the fallback file sink links no session (it is no SessionSource)
	}
	if _, ok := a.opts.Audit.(SessionSource); !ok {
		return false
	}
	if who.Detection == nil { // an actor Options set resolves no detection (sessionPlace)
		det, err := DetectAgent()
		if err != nil {
			return true // unknown: let the lookup decide
		}
		who.Detection = &det
	}
	_, ok := SessionDetailsOf(who, "", a.opts.Home, "", "")
	return ok
}

// actorOfOptions is the actor an open stamps with (state.resolveActor):
// Options.Actor, else Options.ResolveActor, else the identity chain (who
// is set only then).
func actorOfOptions(ctx context.Context, opts Options) (ids.ID[ids.Actor], identity.Resolved, error) {
	switch {
	case !opts.Actor.IsZero():
		return opts.Actor, identity.Resolved{}, nil
	case opts.ResolveActor != nil:
		actor, err := opts.ResolveActor(ctx)
		return actor, identity.Resolved{}, err
	}
	who, err := resolveIdentity(ctx, opts)
	if err != nil {
		return ids.ID[ids.Actor]{}, identity.Resolved{}, err
	}
	actor, err := who.ActorID() // the first key's id after an email change
	return actor, who, err
}
