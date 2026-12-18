package wire

import "context"

// rowsOnlyReadKey marks a step whose reads only name, list or get rows
// (withRowsOnlyRead).
type rowsOnlyReadKey struct{}

// withRowsOnlyRead is ctx for a step that only names, lists or gets rows
// (engine RowNames, List, ListIDs, Get read the row files, never a cache):
// hookRowsState opens it through the row-only open (rowState), as a git
// hook's read, so no cache is built for it. A later full read of the same
// App (state) still runs what the row-only open skipped first.
//
// Why (bug hunt H-403, devco:D-1141): lore doctor's copied_id check opens
// every folder of a store attached whole and lists the rows of a store
// that cannot name its row files; the full open it took built the whole
// cache of those folders (~108 s of a 1.26M-row store's ~145 s first lore
// doctor) for a check that reads no cache.
func withRowsOnlyRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, rowsOnlyReadKey{}, true)
}

// rowsOnlyRead reports a step marked withRowsOnlyRead.
func rowsOnlyRead(ctx context.Context) bool {
	on, _ := ctx.Value(rowsOnlyReadKey{}).(bool)
	return on
}
