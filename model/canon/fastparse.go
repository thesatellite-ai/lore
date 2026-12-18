package canon

// fastparse.go — the byte scanner parse runs first (devco:D-1142, bug
// hunt H-405).
//
// Why: every row file lore reads is parsed here, and encoding/json's
// Decoder.Token boxes every token in an interface and copies every string
// twice: most of the CPU of a cold commit check that reads the ~10,000 row
// files of a team store, and of the first build of a store's cache. The
// scanner reads plain JSON in one pass into the same tree parseStd builds.
// It answers only when it is sure of parseStd's answer: anything else (any
// error, a \u escape, bytes that are not UTF-8, nesting past MaxDepth, a
// repeated key) makes it give up, and parse asks parseStd, so the tree and
// every error stay exactly what they were. TestParseFastMatchesStd holds
// the two to the same answer.

import "unicode/utf8"

// The literals of the three JSON words, shared by every node that holds
// one (appendCompact copies them; nothing writes to them).
var (
	litTrue  = []byte("true")
	litFalse = []byte("false")
	litNull  = []byte("null")
)

// fastParser is one scan over b.
type fastParser struct {
	b []byte
	i int
}

// parseFast parses b as exactly one JSON value; ok is false when it
// leaves b to parseStd (see the file comment).
func parseFast(b []byte) (node, bool) {
	p := fastParser{b: b}
	p.space()
	n, ok := p.value(0)
	if !ok {
		return node{}, false
	}
	p.space()
	return n, p.i == len(p.b)
}

// space skips JSON whitespace.
func (p *fastParser) space() {
	for p.i < len(p.b) {
		switch p.b[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

// value reads the value at p.i; depth is that of the composite holding
// it, as parseValue counts.
func (p *fastParser) value(depth int) (node, bool) {
	if p.i >= len(p.b) {
		return node{}, false
	}
	switch c := p.b[p.i]; {
	case c == '{':
		p.i++
		return p.object(depth + 1)
	case c == '[':
		p.i++
		return p.array(depth + 1)
	case c == '"':
		s, ok := p.str()
		if !ok {
			return node{}, false
		}
		return node{kind: KindString, lit: String(s), str: s}, true
	case c == 't':
		return p.word(litTrue, KindBool)
	case c == 'f':
		return p.word(litFalse, KindBool)
	case c == 'n':
		return p.word(litNull, KindNull)
	case c == '-' || (c >= '0' && c <= '9'):
		return p.number()
	}
	return node{}, false
}

// word reads the literal lit (true, false, null).
func (p *fastParser) word(lit []byte, k Kind) (node, bool) {
	if len(p.b)-p.i < len(lit) || string(p.b[p.i:p.i+len(lit)]) != string(lit) {
		return node{}, false
	}
	p.i += len(lit)
	return node{kind: k, lit: lit}, true
}

// object reads an object after its '{'.
func (p *fastParser) object(depth int) (node, bool) {
	if depth > MaxDepth {
		return node{}, false
	}
	n := node{kind: KindObject}
	p.space()
	if p.i < len(p.b) && p.b[p.i] == '}' {
		p.i++
		return n, true
	}
	for {
		p.space()
		if p.i >= len(p.b) || p.b[p.i] != '"' {
			return node{}, false
		}
		key, ok := p.str()
		if !ok {
			return node{}, false
		}
		p.space()
		if p.i >= len(p.b) || p.b[p.i] != ':' {
			return node{}, false
		}
		p.i++
		p.space()
		v, ok := p.value(depth)
		if !ok {
			return node{}, false
		}
		n.members = append(n.members, member{key: key, val: v})
		p.space()
		if p.i >= len(p.b) {
			return node{}, false
		}
		switch p.b[p.i] {
		case ',':
			p.i++
			continue
		case '}':
			p.i++
			if n.checkDuplicates() != nil {
				return node{}, false // parseStd names the key
			}
			return n, true
		}
		return node{}, false
	}
}

// array reads an array after its '['.
func (p *fastParser) array(depth int) (node, bool) {
	if depth > MaxDepth {
		return node{}, false
	}
	n := node{kind: KindArray}
	p.space()
	if p.i < len(p.b) && p.b[p.i] == ']' {
		p.i++
		return n, true
	}
	for {
		p.space()
		v, ok := p.value(depth)
		if !ok {
			return node{}, false
		}
		n.elems = append(n.elems, v)
		p.space()
		if p.i >= len(p.b) {
			return node{}, false
		}
		switch p.b[p.i] {
		case ',':
			p.i++
			continue
		case ']':
			p.i++
			return n, true
		}
		return node{}, false
	}
}

// str reads a string at p.i (its opening quote) and returns its text. It
// gives up on a \u escape, a control byte and bytes that are not UTF-8,
// which parseStd reads (or refuses) as encoding/json does.
func (p *fastParser) str() (string, bool) {
	p.i++ // the opening quote
	start := p.i
	var buf []byte // the text so far, once an escape was met
	for p.i < len(p.b) {
		c := p.b[p.i]
		switch {
		case c == '"':
			var out []byte
			if buf == nil {
				out = p.b[start:p.i]
			} else {
				out = append(buf, p.b[start:p.i]...)
			}
			p.i++
			if !utf8.Valid(out) {
				return "", false
			}
			return string(out), true
		case c == '\\':
			if p.i+1 >= len(p.b) {
				return "", false
			}
			var r byte
			switch p.b[p.i+1] {
			case '"':
				r = '"'
			case '\\':
				r = '\\'
			case '/':
				r = '/'
			case 'b':
				r = '\b'
			case 'f':
				r = '\f'
			case 'n':
				r = '\n'
			case 'r':
				r = '\r'
			case 't':
				r = '\t'
			default:
				return "", false // \u (surrogates and their pairs) and anything else
			}
			buf = append(append(buf, p.b[start:p.i]...), r)
			p.i += 2
			start = p.i
		case c < 0x20:
			return "", false
		default:
			p.i++
		}
	}
	return "", false
}

// number reads a number literal in JSON's grammar:
// -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?
func (p *fastParser) number() (node, bool) {
	start := p.i
	if p.b[p.i] == '-' {
		p.i++
	}
	digits := func() int {
		n := 0
		for p.i < len(p.b) && p.b[p.i] >= '0' && p.b[p.i] <= '9' {
			p.i++
			n++
		}
		return n
	}
	switch {
	case p.i < len(p.b) && p.b[p.i] == '0':
		p.i++
	case digits() == 0:
		return node{}, false
	}
	if p.i < len(p.b) && p.b[p.i] == '.' {
		p.i++
		if digits() == 0 {
			return node{}, false
		}
	}
	if p.i < len(p.b) && (p.b[p.i] == 'e' || p.b[p.i] == 'E') {
		p.i++
		if p.i < len(p.b) && (p.b[p.i] == '+' || p.b[p.i] == '-') {
			p.i++
		}
		if digits() == 0 {
			return node{}, false
		}
	}
	return node{kind: KindNumber, lit: p.b[start:p.i:p.i]}, true
}
