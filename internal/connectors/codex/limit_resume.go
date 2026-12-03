package codex

import (
	"encoding/json"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const codexLimitSource = "usage_limit_exceeded"

func codexLimitObservation(record *rolloutRecord) localroom.LimitObservation {
	o := localroom.LimitObservation{}
	switch record.Payload.Type {
	case "task_started":
		// Queue-driven turns are explicitly attributed to the native queue.
		trigger := record.Payload.TurnAttribution.Trigger
		o.PersonStarted = trigger == "user" || trigger == "exec" || trigger == "tui"
	case "task_complete":
		o.Succeeded = record.Payload.Error == nil
		if record.Payload.Error != nil {
			var failure struct {
				Code string `json:"codex_error_info"`
			}
			if json.Unmarshal(*record.Payload.Error, &failure) == nil && failure.Code == codexLimitSource {
				o.Source = "codex"
			}
		}
	}
	o.At = *recordTime(record)
	return o
}

func (observer *rolloutObserver) observeLimitTurn(record *rolloutRecord) {
	if observer.publishLimit == nil || recordTime(record) == nil {
		return
	}
	o := codexLimitObservation(record)
	if o.Source != "" {
		observer.limitRefusalAt = o.At
	} else if o.PersonStarted || o.Succeeded {
		observer.limitRefusalAt = time.Time{}
	} else {
		return
	}
	observer.publishLimit(o)
}

// Only rate-limit snapshots recorded at or after the turn refusal can date
// that refusal. A usage percentage on its own is never an opening signal.
func (observer *rolloutObserver) observeLimitWindows(windows []connectorchat.RuntimeLimitWindow) {
	if observer.publishLimit == nil || observer.limitRefusalAt.IsZero() || len(windows) == 0 {
		return
	}
	at := windows[0].ObservedAt
	if at.Before(observer.limitRefusalAt) {
		return
	}
	observer.publishLimit(localroom.LimitObservation{Source: "codex", At: at, ResetOnly: true, RefusalAt: observer.limitRefusalAt,
		ResetsAt: connectorchat.LatestExhaustedReset(windows)})
}
