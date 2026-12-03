package copilot

import (
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func copilotLimitObservation(subject, kind, errorType string, previous nativeStatus, at time.Time) localroom.LimitObservation {
	o := localroom.LimitObservation{Subject: subject, At: at}
	switch {
	case kind == "error" && (errorType == "quota" || errorType == "rate_limit"):
		o.Source = "copilot"
	case kind == "idle" && previous.workState == "working" && previous.availability == "available":
		o.Succeeded = true
	case kind == "person_working":
		o.PersonStarted = true
	}
	return o
}
