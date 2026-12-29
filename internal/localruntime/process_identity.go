package localruntime

// ProcessIdentity identifies one local process across PID reuse.
type ProcessIdentity struct {
	PID     int    `json:"pid"`
	Started uint64 `json:"started,string"`
}

func IdentifyProcess(pid int) (ProcessIdentity, error) {
	started, err := ProcessStartTicks(pid)
	return ProcessIdentity{PID: pid, Started: started}, err
}

// ProcessAncestry reads a process's identity and parent from the same kernel process record.
func ProcessAncestry(pid int) (ProcessIdentity, int, error) {
	started, parent, err := processStat(pid)
	return ProcessIdentity{PID: pid, Started: started}, parent, err
}
