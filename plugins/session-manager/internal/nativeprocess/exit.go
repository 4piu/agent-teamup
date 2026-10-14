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
