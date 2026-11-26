//go:build !darwin || !cgo

package wake

type powerMonitor struct{}

func openPowerMonitor() powerMonitor     { return powerMonitor{} }
func (powerMonitor) registered() bool    { return false }
func (powerMonitor) close()              {}
func (powerMonitor) sample() powerSample { return powerSample{} }
