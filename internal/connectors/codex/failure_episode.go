package codex

import (
	"context"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
)

// A failed turn leaves a managed Codex thread at native systemError until a turn starts, so nothing starts one by
// itself. The connector owns one in-memory episode per binding: it publishes why the worker is unavailable and, for a
// temporary failure, starts a turn with a wake on a doubling backoff while the member has unread mail.
//
// Decision: the episode is the connector's, not core's. Serves: the retry needs native status, which only the
// connector reads, and one read path (the activity ticker). Evidence: the wake loop already owns that ticker and the
// published activity. Alternative: core's wake batches, which cannot see native status. Cost: a connector restart
// loses the episode and the backoff starts over at its first delay, so a crash loop cannot skip the backoff.

type failureClass int

const (
	classTemporary failureClass = iota + 1
	classPermanent
)

// failureClasses is the classification of Codex's codexErrorInfo kinds (codex-cli 0.162.1). A kind that is not
// listed, and an empty kind, is permanent. Adding a kind is a contract change.
var failureClasses = map[string]failureClass{
	"serverOverloaded": classTemporary, "flexUnavailable": classTemporary, "rateLimitExceeded": classTemporary,
	"internalServerError": classTemporary, "httpConnectionFailed": classTemporary, "responseStreamConnectionFailed": classTemporary,
	"responseStreamDisconnected": classTemporary, "responseTooManyFailedAttempts": classTemporary,
	"unauthorized": classPermanent, "usageLimitExceeded": classPermanent, "sessionBudgetExceeded": classPermanent,
	"contextWindowExceeded": classPermanent, "cyberPolicy": classPermanent, "misalignmentPolicyViolation": classPermanent,
	"tooManyDenials": classPermanent, "badRequest": classPermanent, "threadRollbackFailed": classPermanent,
	"sandboxError": classPermanent, "activeTurnNotSteerable": classPermanent, "other": classPermanent,
}

func classOfFailure(kind string) failureClass {
	if class, ok := failureClasses[kind]; ok {
		return class
	}
	return classPermanent
}

func mergeFailureClass(a, b failureClass) failureClass {
	if a == classPermanent || b == classPermanent {
		return classPermanent
	}
	return classTemporary
}

// failureSummaries is stable Teamup text chosen by kind. A provider's own message is third-party free text and is
// never published; it stays in the manager's turn log.
var failureSummaries = map[string]string{
	"serverOverloaded": "The model is at capacity.", "flexUnavailable": "The model is at capacity.",
	"rateLimitExceeded":    "The provider's rate limit was reached.",
	"internalServerError":  "The provider had a server error.",
	"httpConnectionFailed": "The connection to the provider failed.", "responseStreamConnectionFailed": "The connection to the provider failed.",
	"responseStreamDisconnected": "The connection to the provider failed.", "responseTooManyFailedAttempts": "The connection to the provider failed.",
	"unauthorized":       "The provider needs sign-in.",
	"usageLimitExceeded": "The usage limit was reached.", "sessionBudgetExceeded": "The usage limit was reached.",
	"contextWindowExceeded": "The conversation is too long for the model.",
	"cyberPolicy":           "The provider refused the request.", "misalignmentPolicyViolation": "The provider refused the request.",
	"tooManyDenials": "Too many actions were denied.",
}

const (
	defaultFailureSummary   = "The last turn failed."
	permanentFailureSuffix  = " Someone needs to act."
	failureCodeTemporary    = "turn_failed.temporary"
	failureCodePermanent    = "turn_failed.permanent"
	defaultWakeRetryMinimum = time.Minute
	defaultWakeRetryMaximum = 15 * time.Minute
)

type episodeState int

const (
	episodeNone episodeState = iota
	episodeWaiting
	episodeAttempting
)

// nativeObservation is one status read, reduced to what the episode needs.
type nativeObservation struct {
	status    string     // idle, busy, failed or unknown
	evidence  *time.Time // idle and busy: the driver's observation time
	failureID string     // failed only: the failed turn's identity; the empty ID is its own identity
	kind      string     // failed only: the failure kind
	at        time.Time
}

type failureEpisode struct {
	state     episodeState
	class     failureClass
	n         int
	failureID string
	kind      string
	firstSeen time.Time // when the current failure was first observed, never the per-read time
	nextAt    time.Time // temporary only; the zero time means no automatic start
	// mailChecked records that the due attempt found no unread mail; it runs on the next mailbox wake.
	mailChecked bool
	mailRetryAt time.Time
	// suspended is set while the member's durable delivery fence (Pause) is active: no start is sent and there is no
	// timer until a reset wake shows the fence released.
	suspended bool
}

type delayFunc func(n int) time.Duration

func (episode *failureEpisode) reset() { *episode = failureEpisode{} }

func (episode *failureEpisode) schedule(from time.Time, delay delayFunc) {
	episode.mailChecked, episode.mailRetryAt = false, time.Time{}
	if episode.suspended {
		episode.nextAt = time.Time{}
		return
	}
	if episode.class == classTemporary {
		episode.nextAt = from.Add(delay(episode.n))
	} else {
		episode.nextAt = time.Time{}
	}
}

// observe applies one status read and reports whether the published activity may have changed.
func (episode *failureEpisode) observe(observation nativeObservation, now time.Time, delay delayFunc) bool {
	switch observation.status {
	case "idle":
		changed := episode.state != episodeNone
		episode.reset()
		return changed
	case "busy":
		if episode.state == episodeWaiting {
			episode.state, episode.suspended = episodeAttempting, false
		}
		return false
	case "failed":
		return episode.observeFailed(observation, now, delay)
	default:
		// Unknown is not failure: a due attempt is deferred at the same delay, never doubled.
		if episode.state == episodeWaiting && episode.class == classTemporary && !episode.suspended && !now.Before(episode.nextAt) {
			episode.schedule(now, delay)
			return true
		}
		return false
	}
}

func (episode *failureEpisode) observeFailed(observation nativeObservation, now time.Time, delay delayFunc) bool {
	switch {
	case episode.state == episodeNone:
		*episode = failureEpisode{state: episodeWaiting, class: classOfFailure(observation.kind), n: 1,
			failureID: observation.failureID, kind: observation.kind, firstSeen: observation.at}
		episode.schedule(observation.at, delay)
		return true
	case observation.failureID == episode.failureID:
		if episode.state == episodeAttempting {
			// The attempt started no turn: back to waiting, the same n, one delay from now.
			episode.state = episodeWaiting
			episode.schedule(now, delay)
			return true
		}
		return false
	default:
		// A turn started and failed between reads: one episode, the next ordinal.
		episode.class = mergeFailureClass(episode.class, classOfFailure(observation.kind))
		episode.n++
		episode.state, episode.failureID, episode.kind, episode.firstSeen = episodeWaiting, observation.failureID, observation.kind, observation.at
		episode.schedule(observation.at, delay)
		return true
	}
}

// suspend stops the timer while the delivery fence is active; n is unchanged.
func (episode *failureEpisode) suspend() {
	episode.suspended, episode.nextAt = true, time.Time{}
}

// release ends a suspension: a temporary episode becomes due now, so its one immediate start can run.
func (episode *failureEpisode) release(now time.Time) {
	if !episode.suspended {
		return
	}
	episode.suspended, episode.mailChecked, episode.mailRetryAt = false, false, time.Time{}
	if episode.class == classTemporary {
		episode.nextAt = now
	}
}

// refused records a definite refusal of a wake start: the backoff grows, the failure stays the same.
func (episode *failureEpisode) refused(now time.Time, delay delayFunc) {
	episode.state = episodeWaiting
	episode.n++
	episode.schedule(now, delay)
}

// activity is what the member shows while the episode waits.
func (episode *failureEpisode) activity() nativeActivity {
	summary, ok := failureSummaries[episode.kind]
	if !ok {
		summary = defaultFailureSummary
	}
	reason := &connectorchat.Reason{Code: failureCodeTemporary, Summary: summary}
	if episode.class == classPermanent {
		reason.Code, reason.Summary = failureCodePermanent, summary+permanentFailureSuffix
	} else if !episode.nextAt.IsZero() {
		retry := episode.nextAt
		reason.RetryAt = &retry
	}
	observed := episode.firstSeen
	return nativeActivity{Status: "unavailable", Reason: reason, ObservedAt: &observed}
}

// backoffDelay is min * 2^(n-1), capped at max.
func backoffDelay(n int, minimum, maximum time.Duration) time.Duration {
	delay := minimum
	for step := 1; step < n && delay < maximum; step++ {
		delay *= 2
	}
	if delay > maximum {
		delay = maximum
	}
	return delay
}

func (room *localRoom) now() time.Time {
	if room.clock != nil {
		return room.clock()
	}
	return time.Now()
}

// retryDelay uses the snapshot committed with the current room session.
func (room *localRoom) retryDelay(n int) time.Duration {
	bounds := room.retryBounds
	if bounds == nil {
		bounds = func() (time.Duration, time.Duration, error) {
			value, err := room.PresentationSettings(context.Background())
			return time.Duration(value.WakeRetryMinMS) * time.Millisecond, time.Duration(value.WakeRetryMaxMS) * time.Millisecond, err
		}
	}
	minimum, maximum, err := bounds()
	if err != nil || minimum <= 0 || maximum < minimum {
		minimum, maximum = defaultWakeRetryMinimum, defaultWakeRetryMaximum
	}
	return backoffDelay(n, minimum, maximum)
}

// publishActivity records and publishes the episode's activity, or the plain observation when there is none.
func (room *localRoom) publishActivity(ctx context.Context, status nativeActivity) {
	room.nativeActivity = status
	publishCtx, cancel := context.WithTimeout(connectorchat.Passive(ctx), localRequestTimeout)
	_ = room.UpdateStatus(publishCtx, status)
	cancel()
}

// attemptWakeStart sends the due wake start of a temporary episode. wakeArrived is true when a mailbox wake came in
// during this pass. It reports whether a start was accepted or may have been, so the pending hints are spent.
func (room *localRoom) attemptWakeStart(ctx context.Context, wakeArrived bool) bool {
	episode := &room.episode
	now := room.now()
	if room.managedDriver == nil || episode.state != episodeWaiting || episode.class != classTemporary || episode.suspended || now.Before(episode.nextAt) {
		return false
	}
	// Only a read of the same failure licenses a start; any other status was handled when it was observed.
	if room.lastObservation.status != "failed" || room.lastObservation.failureID != episode.failureID {
		return false
	}
	if (episode.mailChecked && !wakeArrived) || now.Before(episode.mailRetryAt) {
		return false
	}
	summary, err := room.MailboxSummary(ctx)
	if err != nil {
		episode.mailRetryAt = now.Add(5 * time.Second)
		return false
	}
	if summary.UnreadTotal == 0 {
		episode.mailChecked = true
		return false
	}
	episode.mailChecked = false
	// The durable delivery fence is authoritative: one read before each due start, none while suspended.
	if room.fenceFresh {
		room.fenceFresh = false
	} else {
		state, err := room.DeliveryFenceState(ctx)
		if err != nil {
			episode.mailRetryAt = now.Add(5 * time.Second)
			return false
		}
		room.fenceActive = state != "released"
		if room.fenceActive {
			episode.suspend()
			room.publishActivity(ctx, episode.activity())
			return false
		}
	}
	inputID, err := identity.Generate("inp")
	if err != nil {
		return false
	}
	outcome := runNativeManaged(ctx, room.managedDriver, StartTurnMethodID, inputID, connectorchat.FormatMailboxSummary(summary))
	switch outcome.state {
	case "succeeded", "outcome_unknown":
		// An outcome that is not definite may have started a turn: the next reads settle it, and it is never retried blindly.
		episode.state = episodeAttempting
		room.publishActivity(ctx, nativeActivity{Status: "busy", ObservedAt: timePointer(room.now())})
		return true
	}
	if outcome.code == "native_busy" {
		room.settleBusyRefusal(ctx)
		return false
	}
	episode.refused(room.now(), room.retryDelay)
	room.publishActivity(ctx, episode.activity())
	return false
}

// settleBusyRefusal handles a start that Codex refused as busy: re-read once. A busy read means another path started
// a turn; the same failure means a definite refusal; anything else is handled as that status.
func (room *localRoom) settleBusyRefusal(ctx context.Context) {
	episode := &room.episode
	observation := room.readObservation(ctx)
	room.lastObservation = observation
	now := room.now()
	switch {
	case observation.status == "busy":
		episode.state = episodeAttempting
		room.publishActivity(ctx, nativeActivity{Status: "busy", ObservedAt: timePointer(observation.at)})
	case observation.status == "failed" && observation.failureID == episode.failureID:
		episode.refused(now, room.retryDelay)
		room.publishActivity(ctx, episode.activity())
	default:
		room.applyObservation(ctx, observation)
	}
}

func timePointer(value time.Time) *time.Time { return &value }

// onResetWake reads the member's fence once when a registration or reset wake arrives. A released fence ends a
// suspension, so a fence-suspended temporary episode gets exactly one immediate start (the caller runs the attempt in
// the same pass). A reset wake from a cold reconnect finds nothing suspended and changes nothing.
func (room *localRoom) onResetWake(ctx context.Context) {
	state, err := room.DeliveryFenceState(ctx)
	if err != nil {
		return
	}
	episode := &room.episode
	room.fenceActive = state != "released"
	if room.fenceActive {
		if episode.state == episodeWaiting && episode.class == classTemporary && !episode.suspended {
			episode.suspend()
			room.publishActivity(ctx, episode.activity())
		}
		return
	}
	if episode.suspended {
		episode.release(room.now())
		room.fenceFresh = true
		room.publishActivity(ctx, episode.activity())
	}
}
