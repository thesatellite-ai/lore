//go:build loretest

package wire

// PanicHoldingLock panics while holding the App's lock, as a fault in the
// middle of an open does. Test builds only: the host's test seam calls it
// to check a panicking command still exits (devco:D-1060).
func (a *App) PanicHoldingLock() {
	a.mu.Lock()
	panic("a panic the test asked for, under the App's lock")
}
