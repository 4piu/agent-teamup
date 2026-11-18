package conversation

import "context"

// ReadStats measures actual disk reads for the scale oracle. The caller owns
// one value per completed read; it never contains native text.
type ReadStats struct {
	BytesRead     int64
	LineBytesKept int64
}
type statsKey struct{}

func WithReadStats(ctx context.Context, stats *ReadStats) context.Context {
	return context.WithValue(ctx, statsKey{}, stats)
}
func recordStats(ctx context.Context, s *diskScan) {
	if stats, ok := ctx.Value(statsKey{}).(*ReadStats); ok {
		stats.BytesRead = s.read
		stats.LineBytesKept = s.kept
	}
}
