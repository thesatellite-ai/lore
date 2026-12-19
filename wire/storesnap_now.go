package wire

// storesnap_now.go — tracing for an answer kept outside wire from the
// stores' snapshot read now (the private render's kept files, renderhost
// render_private_kept.go; devco:D-1148, bug hunt H-409; the key itself is
// App.StoreKeysNow, storesnap_keys.go, devco:D-1152).
//
// Why: after every `lore sync` the private render listed every row of
// the internal stores' tables from the row files (1.2 s of a 1.8 s sync
// on the measured shape A) to write the same files again. The snapshot
// the leak index keeps (storesnap.go) tells, from files and one `git
// status` per store clone, whether anything a store gives changed; a
// render that keeps it next to its files can skip the rows when it did
// not.

import "io"

// Trace is the LORE_TRACE=1 line printer of a step outside wire (counts
// and timings only, never row content); a no-op when tracing is off.
func Trace(w io.Writer) func(string) { return leakTrace(w) }
