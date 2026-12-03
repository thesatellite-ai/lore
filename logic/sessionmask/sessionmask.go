// Package sessionmask masks tool session ids in command output (layer L1,
// stdlib and logic/agentdetect only).
//
// Why (PASS3-A-7, owner, supersedes FB-SESS-2): session ids are
// internal-only (AGENT_IDENTITY 9, R11/OQ14). Masking only the ids read
// from lore.db failed open: while lore.db was unreadable the list was
// empty and a session id in output printed in clear. The mask therefore
// never depends on lore.db: it always masks
//
//	shape   every UUID-shaped token (8-4-4-4-12 hex, either case): the
//	        shape of every built-in tool's session id (Claude Code,
//	        Codex, opencode's tail, Amp's T-<uuid> tail, ...)
//	env     the value of every session variable a built-in detector
//	        reads (agentdetect SessionEnv, plus LORE_SESSION), whatever
//	        its shape: the current session is known without lore.db
//	known   any extra ids the caller passes (lore.db's list when it can
//	        be read): an addition, never a precondition
//
// Lore's own ids (prefix_32hex, no dashes) are not UUID-shaped, so row ids
// stay readable. A token shorter than MinIDLen is never masked by value:
// it would match ordinary text (the same floor as the write-time rule).
package sessionmask

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/logic/agentdetect"
)

// Redacted replaces a masked session id; the wording follows the whoami
// redaction ("session <redacted>", AGENT_IDENTITY 9).
const Redacted = "<redacted>"

// MinIDLen is the shortest id masked by value (known or env ids).
const MinIDLen = 8

// EnvLoreSession is lore's own agent session variable (`lore agent
// start`, saas identity.EnvSession); it is masked like a tool's.
const EnvLoreSession = "LORE_SESSION"

// uuidShape matches a canonical UUID not glued to other hex digits on
// either side (a longer hex run is not a UUID). A dash or a letter
// prefix is fine ("T-<uuid>", "ses-<uuid>"): masking more is the safe
// side. Go regexp has no look-around, so the guard characters are
// captured and put back by Mask.
var uuidShape = regexp.MustCompile(`(^|[^0-9A-Fa-f])([0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12})($|[^0-9A-Fa-f])`)

// EnvNames lists every environment variable that carries a session id:
// each built-in detector's SessionEnv and LORE_SESSION, sorted, no
// duplicates. Only these names are read (AGENT_IDENTITY 9 allowlist).
func EnvNames() []string {
	names := []string{EnvLoreSession}
	for _, d := range agentdetect.Builtin() {
		names = append(names, d.SessionEnv...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// EnvIDs returns the session ids set in the environment read by getenv
// (EnvNames only), trimmed, empty values dropped.
func EnvIDs(getenv func(string) string) []string {
	var out []string
	for _, n := range EnvNames() {
		if v := strings.TrimSpace(getenv(n)); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// pathToken finds a word that may be a local path: after the start of the
// text, a space, a quote, a backtick, "(", "=" or "[", an optional
// file:// and an optional "~" or drive letter, then a slash, up to the
// next space, quote, backtick or closing bracket. localPath decides.
var pathToken = regexp.MustCompile("(^|[\\s\"'`(=\\[])((?:file://)?(?:~|[A-Za-z]:)?[/\\\\][^\\s\"'`)\\]]*)")

// pathSlot marks a protected path while Mask works on the rest (a NUL is
// never part of command output text or a session id).
const pathSlot = "\x00"

// localPath reports whether tok is a plain local path: rooted (/, ~/, a
// drive letter, or file:// before one) with at least two separators, so
// "/<uuid>" alone, a URL's path (after "host:" or "//host") and a ratio
// ("1/2") are not paths. Paths are shown as they are (owner report
// 2026-11-11: a hint that redacted the middle of a scratch folder path
// gave a command nobody could run): a folder named after a session is
// still only a folder, and the person needs the real path to use it.
func localPath(tok string) bool {
	rest := strings.TrimPrefix(tok, "file://")
	switch {
	case strings.HasPrefix(rest, "~/"), strings.HasPrefix(rest, "/"):
	case len(rest) > 2 && rest[1] == ':' && (rest[2] == '/' || rest[2] == '\\'):
	default:
		return false
	}
	if strings.HasPrefix(rest, "//") {
		return false // a scheme-relative url (//host/…), never a local path
	}
	return strings.Count(rest, "/")+strings.Count(rest, "\\") >= 2
}

// Mask returns text with every UUID-shaped token and every id in known
// (MinIDLen or longer) replaced by Redacted. Longer ids are replaced
// first, so an id that contains another is masked whole. A plain local
// path (localPath) is left as it is, whatever it holds.
//
// It works one line at a time (devco:D-1070): over a whole multi-megabyte
// output (`lore task list --everywhere --json`, 9000 rows, 4 MB) Go's
// regexp falls back to its slowest engine and the mask took 0.7 s, more
// than the read itself; per line it uses the fast one, and a line with no
// slash, backslash or dash skips the patterns. The answer is the same: no
// path token, UUID or guard character spans a newline (each pattern stops
// at whitespace or needs hex around it, and a line start stands where the
// newline before it was, which both guards accept). A known id holding a
// line break keeps the whole-text pass.
func Mask(text string, known []string) string {
	if !strings.Contains(text, "\n") || slices.ContainsFunc(known, func(id string) bool { return strings.ContainsAny(id, "\r\n") }) {
		return maskText(text, known)
	}
	var b strings.Builder
	b.Grow(len(text))
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(maskText(line, known))
	}
	return b.String()
}

// maskText is Mask over one piece of text: protect the local paths, mask
// the ids, put the paths back. A text with no slash or backslash holds
// no path, and one with no dash no UUID: those passes are skipped.
func maskText(text string, known []string) string {
	if !strings.ContainsAny(text, "/\\") {
		return maskIDs(text, known)
	}
	var paths []string
	text = pathToken.ReplaceAllStringFunc(text, func(m string) string {
		sub := pathToken.FindStringSubmatch(m)
		if len(sub) != 3 || !localPath(sub[2]) {
			return m
		}
		paths = append(paths, sub[2])
		return sub[1] + pathSlot + strconv.Itoa(len(paths)-1) + pathSlot
	})
	text = maskIDs(text, known)
	for i, p := range paths {
		text = strings.Replace(text, pathSlot+strconv.Itoa(i)+pathSlot, p, 1)
	}
	return text
}

// maskIDs is Mask without the path rule.
func maskIDs(text string, known []string) string {
	ids := make([]string, 0, len(known))
	for _, id := range known {
		if id = strings.TrimSpace(id); len(id) >= MinIDLen {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int { return len(b) - len(a) })
	for _, id := range ids {
		text = strings.ReplaceAll(text, id, Redacted)
	}
	// Two adjacent UUIDs share one guard character, so one pass can skip
	// the second; repeat until nothing matches (each pass shrinks text).
	// A UUID has dashes: a text with none skips the pattern.
	for strings.Contains(text, "-") && uuidShape.MatchString(text) {
		text = uuidShape.ReplaceAllString(text, "${1}"+Redacted+"${3}")
	}
	return text
}

// MaskBytes is Mask over a byte slice (rendered JSON or text).
func MaskBytes(b []byte, known []string) []byte {
	return []byte(Mask(string(b), known))
}
