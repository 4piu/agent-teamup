//go:build !windows

package connectorchat

// ProcessDescendsFrom reports whether process is ancestor itself or has it in its parent chain.
func ProcessDescendsFrom(process, ancestor int) bool {
	for steps := 0; steps < 256 && process > 0; steps++ {
		if process == ancestor {
			return true
		}
		parent, ok := processParent(process)
		if !ok || parent == process {
			return false
		}
		process = parent
	}
	return false
}
