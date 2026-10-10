package connectorchat

import "context"

// The intent header every connector request carries. These literals mirror
// internal/activity in the core.
const (
	IntentHeader  = "Teamup-Intent"
	IntentUse     = "use"
	IntentPassive = "passive"
)

type intentKey struct{}

// Passive marks ctx as background work: a heartbeat, a status report, an
// event stream, a delivery pump or a startup lookup. A passive request never
// starts the server; when contact is lost the room goes dormant and waits for
// a running server instead.
func Passive(ctx context.Context) context.Context {
	return context.WithValue(ctx, intentKey{}, IntentPassive)
}

// Use marks ctx as a model-facing tool call or join. It may start the server.
// An unmarked context is a use.
func Use(ctx context.Context) context.Context {
	return context.WithValue(ctx, intentKey{}, IntentUse)
}

// IsPassive reports whether ctx carries passive intent.
func IsPassive(ctx context.Context) bool {
	value, _ := ctx.Value(intentKey{}).(string)
	return value == IntentPassive
}

// IntentOf returns the header value for ctx.
func IntentOf(ctx context.Context) string {
	if IsPassive(ctx) {
		return IntentPassive
	}
	return IntentUse
}
