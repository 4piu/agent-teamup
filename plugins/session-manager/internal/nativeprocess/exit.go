package nativeprocess

// PublishExit publishes a process exit the caller has already observed, after
// its Wait or read loop completed; it is not itself evidence of exit. Close
// returns once it receives from wait, and callers then treat done as proof of
// exit, so done is closed before the send.
func PublishExit(done chan<- struct{}, wait chan<- error, err error) {
	close(done)
	wait <- err
	close(wait)
}

// ProcessExit reports how a process ended: Wait's result, the standard error
// it wrote, and the caller's other evidence about the same end.
type ProcessExit struct {
	Wait   error
	Stderr string
	Err    error
}

func (e *ProcessExit) Error() string {
	status := "exit status 0"
	if e.Wait != nil {
		status = e.Wait.Error()
	}
	if e.Err != nil {
		return status + ": " + e.Err.Error()
	}
	return status
}

func (e *ProcessExit) Unwrap() []error { return []error{e.Wait, e.Err} }
