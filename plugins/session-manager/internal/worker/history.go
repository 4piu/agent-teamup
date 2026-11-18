package worker

import "context"

// HistoryWorker reads a durable identity snapshot, without calling the actor
// or attaching to the worker process. HostStore's DB supports concurrent reads.
func (s *HostStore) HistoryWorker(ctx context.Context, member string) (WorkerRecord, error) {
	return s.loadWorker(ctx, member)
}
