package sqlite

import (
	"runtime"
	"sync"

	"github.com/thesatellite-ai/lore/store"
)

// The one cache writer decoded every applied row before projecting it, a
// tenth of its time in a cache built from nothing, while the other cores
// waited for it (bug hunt H-294, devco:D-1119). decodeAhead decodes the
// rows of an Apply on the other cores, one chunk ahead of the projection,
// and hands them back in order: the same decodes (decodeApplied is a pure
// function of the row), done earlier.

// decodeChunk is how many rows one decode step covers: big enough to share
// among the cores, small enough that a chunk's decoded rows stay small.
const decodeChunk = 512

// decoder hands out the decodes of rows in order (next), decoding each
// chunk while the caller projects the one before.
type decoder struct {
	rows  []store.Row
	cur   []appliedDecode
	pos   int // the next row's index in rows
	start int // rows' index of cur[0]
	ahead chan []appliedDecode
}

// decodeAhead starts decoding rows; next returns each row's decode in
// rows' order. Rows too few to share decode in the caller.
func decodeAhead(rows []store.Row) *decoder {
	d := &decoder{rows: rows}
	if len(rows) > decodeChunk/4 {
		d.ahead = d.decode(0)
	}
	return d
}

// next is the decode of the next row (decodeApplied's result).
func (d *decoder) next() appliedDecode {
	i := d.pos
	d.pos++
	if d.ahead == nil {
		return decodeApplied(d.rows[i])
	}
	if i-d.start >= len(d.cur) {
		d.cur, d.start = <-d.ahead, i
		if end := i + len(d.cur); end < len(d.rows) {
			d.ahead = d.decode(end)
		}
	}
	return d.cur[i-d.start]
}

// decode decodes the chunk of rows starting at from on several goroutines;
// the channel receives the chunk's decodes once all are done (buffered: a
// caller that stops early leaves nothing waiting).
func (d *decoder) decode(from int) chan []appliedDecode {
	rows := d.rows[from:min(from+decodeChunk, len(d.rows))]
	out := make(chan []appliedDecode, 1)
	go func() {
		ds := make([]appliedDecode, len(rows))
		workers := max(1, min(runtime.GOMAXPROCS(0)-1, len(rows)/64))
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := w; i < len(rows); i += workers {
					ds[i] = decodeApplied(rows[i])
				}
			}()
		}
		wg.Wait()
		out <- ds
	}()
	return out
}
