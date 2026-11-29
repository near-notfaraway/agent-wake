//go:build !linux && (!darwin || !cgo)

package sleep

// Monitor provides the no-op sleep sampler on unsupported platforms.
type Monitor struct{}

func Open() Monitor              { return Monitor{} }
func (Monitor) Registered() bool { return false }
func (Monitor) Close()           {}
func (Monitor) Sample() Sample   { return Sample{} }
