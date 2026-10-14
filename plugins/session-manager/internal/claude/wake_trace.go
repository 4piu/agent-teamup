package claude

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"
)

// WakeTrace is the core's wake trace record shape (internal/waketrace),
// repeated here because plugins cannot import core packages. It carries IDs,
// stage names and codes only, never message text.
type WakeTrace struct {
	Time         string `json:"time"`
	Component    string `json:"component"`
	Stage        string `json:"stage"`
	NativeThread string `json:"native_thread,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Outcome      string `json:"outcome,omitempty"`
}

// EmitWakeTrace writes one record to stderr when TEAMUP_WAKE_TRACE=1.
func EmitWakeTrace(record WakeTrace) {
	if os.Getenv("TEAMUP_WAKE_TRACE") != "1" {
		return
	}
	writeWakeTrace(os.Stderr, record)
}

func writeWakeTrace(writer io.Writer, record WakeTrace) {
	record.Time = time.Now().UTC().Format(time.RFC3339Nano)
	data, err := json.Marshal(record)
	if err != nil {
		return
	}
	// A diagnostic failure never changes the decision it describes.
	_, _ = writer.Write(append(data, '\n'))
}

// streamFailure names why the stream ended without exposing native content:
// the controller's own fixed message, or a generic transport end.
func streamFailure(err error) string {
	var controller *ControllerError
	if errors.As(err, &controller) {
		return controller.Message
	}
	if errors.Is(err, io.EOF) {
		return "stream_ended"
	}
	return "stream_error"
}
