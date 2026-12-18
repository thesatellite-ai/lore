package canon

import (
	"errors"
	"math/rand"
	"strconv"
	"strings"
	"testing"
)

// sameNode reports whether two parsed trees are the same: kinds, literals,
// string texts, members in order and elements.
func sameNode(a, b node) bool {
	if a.kind != b.kind || string(a.lit) != string(b.lit) || a.str != b.str || len(a.members) != len(b.members) || len(a.elems) != len(b.elems) {
		return false
	}
	for i := range a.members {
		if a.members[i].key != b.members[i].key || !sameNode(a.members[i].val, b.members[i].val) {
			return false
		}
	}
	for i := range a.elems {
		if !sameNode(a.elems[i], b.elems[i]) {
			return false
		}
	}
	return true
}

// checkFastMatchesStd fails when parseFast answers doc differently from
// parseStd: it may only answer what parseStd accepts, with the same tree.
func checkFastMatchesStd(t *testing.T, doc []byte) {
	t.Helper()
	fast, ok := parseFast(doc)
	std, err := parseStd(doc)
	if !ok {
		got, perr := parse(doc) // given up: parse is parseStd
		if (perr == nil) != (err == nil) || (err == nil && !sameNode(got, std)) {
			t.Fatalf("parse after the scanner gave up differs from parseStd for %q: %v / %v", doc, perr, err)
		}
		return
	}
	if err != nil {
		t.Fatalf("the scanner accepted %q, parseStd refuses it: %v", doc, err)
	}
	if !sameNode(fast, std) {
		t.Fatalf("the scanner read %q as %s, parseStd as %s", doc, fast.appendCompact(nil), std.appendCompact(nil))
	}
}

// TestParseFastMatchesStd is devco:D-1142 (bug hunt H-405): the byte
// scanner parse runs first answers only what encoding/json's tokenizer
// (parseStd) accepts, with the same tree: escapes, unicode, bytes that are
// not UTF-8, numbers, whitespace, nesting, repeated keys and every byte of
// a broken document; anything else is left to parseStd.
func TestParseFastMatchesStd(t *testing.T) {
	fixed := []string{
		`{}`, `[]`, `""`, `0`, `-0`, `1.5e-3`, `1E+2`, `01`, `-`, `1.`, `.5`, `1e`, `+1`, `-01`, `true`, `false`, `null`, `tru`, `nul`,
		` { "a" : 1 , "b" : [ true , null , "x" ] } `, `{"a":1,}`, `[1,]`, `[1 2]`, `{"a" 1}`, `{"a":1 "b":2}`, `{"a":1}x`, `{"a":1}{}`,
		`{"a":1,"a":2}`, `{"a":1,"\u0061":2}`, `"\u00e9\ud83d\ude00"`, `"\ud800"`, `"\x"`, `"tab	raw"`, "\"nl\nraw\"", `"\"\\\/\b\f\n\r\t"`,
		"\"caf\xc3\xa9\"", "\"bad \xff\"", "\"\xed\xa0\x80\"", `"<b>&amp;</b>"`, "\ufeff{}", `{"a":"b"`, `{"a":`, `[`, `"abc`, `"abc\`,
		strings.Repeat("[", MaxDepth) + strings.Repeat("]", MaxDepth), strings.Repeat("[", MaxDepth+1) + strings.Repeat("]", MaxDepth+1),
		strings.Repeat(`{"a":`, MaxDepth) + `1` + strings.Repeat("}", MaxDepth), strings.Repeat(`{"a":`, MaxDepth+1) + `1` + strings.Repeat("}", MaxDepth+1),
	}
	for _, d := range fixed {
		checkFastMatchesStd(t, []byte(d))
	}
	rng := rand.New(rand.NewSource(1142))
	for range 20000 {
		doc := []byte(genJSON(rng, 0))
		checkFastMatchesStd(t, doc)
		for range 3 { // a broken copy: a byte changed, dropped or added
			m := append([]byte(nil), doc...)
			if len(m) == 0 {
				break
			}
			i := rng.Intn(len(m))
			switch rng.Intn(3) {
			case 0:
				m[i] = genByte(rng)
			case 1:
				m = append(m[:i], m[i+1:]...)
			default:
				m = append(m[:i], append([]byte{genByte(rng)}, m[i:]...)...)
			}
			checkFastMatchesStd(t, m)
		}
	}
}

// TestParseFastReadsRowFiles: the scanner answers lore's own row files
// (escapes of quotes and line breaks, UTF-8 text) itself, so they never
// pay for the tokenizer; the tree is parseStd's.
func TestParseFastReadsRowFiles(t *testing.T) {
	doc := []byte("{\n  \"_table\": \"memories\",\n  \"_v\": 2,\n  \"body\": \"line one\\nline \\\"two\\\" caf\u00e9 \\\\ done\",\n  \"tags\": [\"a\", \"b\"],\n  \"trust_score\": 0.5,\n  \"_o\": {\"git\": {\"state\": \"branch\"}}\n}\n")
	if _, ok := parseFast(doc); !ok {
		t.Fatalf("the scanner gave up on a row file: %s", doc)
	}
	checkFastMatchesStd(t, doc)
	if _, err := parse([]byte(`{"a":1,"a":2}`)); !errors.Is(err, ErrDuplicateKey) {
		t.Errorf("a repeated key: %v, want ErrDuplicateKey", err)
	}
	if _, err := parse([]byte(strings.Repeat("[", MaxDepth+1) + strings.Repeat("]", MaxDepth+1))); !errors.Is(err, ErrTooDeep) {
		t.Errorf("nesting past MaxDepth: %v, want ErrTooDeep", err)
	}
	if _, err := parse([]byte(`{} x`)); !errors.Is(err, ErrTrailing) {
		t.Errorf("trailing data: %v, want ErrTrailing", err)
	}
}

// genByte is a byte the broken copies insert: JSON's own, a control byte
// or one that is not UTF-8.
func genByte(rng *rand.Rand) byte {
	const pick = "{}[]:,\"\\ \t\n0-.eEtfnu1a\x00\x1f\xff\xc3"
	return pick[rng.Intn(len(pick))]
}

// genJSON is a random JSON value (sometimes not valid JSON at all).
func genJSON(rng *rand.Rand, depth int) string {
	ws := func() string { return []string{"", "", " ", "\n  ", "\t", "\r\n"}[rng.Intn(6)] }
	k := rng.Intn(10)
	if depth > 3 && k >= 7 {
		k = rng.Intn(7)
	}
	switch k {
	case 0:
		return genString(rng)
	case 1:
		return []string{"0", "-0", "12", "-3.25", "1e9", "2.5E-07", "123456789012345678901234567890", "1.0", "-0.0e+00"}[rng.Intn(9)]
	case 2:
		return []string{"true", "false", "null"}[rng.Intn(3)]
	case 3, 4, 5, 6:
		return genString(rng)
	case 7, 8:
		var b strings.Builder
		b.WriteString("{" + ws())
		n := rng.Intn(5)
		for i := range n {
			if i > 0 {
				b.WriteString(ws() + "," + ws())
			}
			key := genString(rng)
			if rng.Intn(8) == 0 {
				key = `"k` + strconv.Itoa(rng.Intn(2)) + `"` // sometimes a repeated key
			}
			b.WriteString(key + ws() + ":" + ws() + genJSON(rng, depth+1))
		}
		b.WriteString(ws() + "}")
		return b.String()
	default:
		var b strings.Builder
		b.WriteString("[" + ws())
		for i := range rng.Intn(5) {
			if i > 0 {
				b.WriteString(ws() + "," + ws())
			}
			b.WriteString(genJSON(rng, depth+1))
		}
		b.WriteString(ws() + "]")
		return b.String()
	}
}

// genString is a random JSON string literal: plain text, UTF-8, every
// escape, \u escapes with and without surrogate pairs, raw control bytes
// and bytes that are not UTF-8.
func genString(rng *rand.Rand) string {
	parts := []string{"widgets", "demo-app", " ", "caf\u00e9", "\u65e5\u672c", "\U0001F600", `\"`, `\\`, `\/`, `\b`, `\f`, `\n`, `\r`, `\t`,
		`\u0041`, `\u00e9`, `\ud83d\ude00`, `\ud800`, `\udc00x`, `\u12`, `\x`, "\x01", "\x7f", "\xff", "\xc3", "\xed\xa0\x80", "<&>", "\u2028"}
	var b strings.Builder
	b.WriteByte('"')
	for range rng.Intn(6) {
		b.WriteString(parts[rng.Intn(len(parts))])
	}
	b.WriteByte('"')
	return b.String()
}
