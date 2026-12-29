package teamup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// HostCommand is a command addressed to a managed worker.
type HostCommand struct {
	ID        string          `json:"command_id"`
	MemberID  string          `json:"member_id"`
	Kind      string          `json:"kind"`
	Args      json.RawMessage `json:"args"`
	CreatedAt string          `json:"created_at"`
}

type WorkerSubject struct {
	Namespace string `json:"namespace"`
	Value     string `json:"value"`
}

type WorkerRebind struct {
	CommandID string        `json:"command_id"`
	Subject   WorkerSubject `json:"subject"`
}

type WorkerContext struct {
	UsedTokens   int64  `json:"used_tokens"`
	WindowTokens *int64 `json:"window_tokens"`
}

type RuntimeLimitWindow struct {
	BucketID      string     `json:"bucket_id"`
	BucketLabel   *string    `json:"bucket_label"`
	Slot          string     `json:"slot"`
	Kind          string     `json:"kind"`
	WindowMinutes int        `json:"window_minutes"`
	UsedPercent   float64    `json:"used_percent"`
	ResetsAt      *time.Time `json:"resets_at"`
	ObservedAt    time.Time  `json:"observed_at"`
	Source        string     `json:"source"`
	Historical    bool       `json:"historical"`
}

// ReportLimitWindows maps an adapter observation to the room's worker report.
func ReportLimitWindows(windows []adapter.LimitWindow) []RuntimeLimitWindow {
	out := make([]RuntimeLimitWindow, 0, len(windows))
	for _, w := range windows {
		var label *string
		if w.BucketLabel != "" {
			label = new(w.BucketLabel)
		}
		var reset *time.Time
		if !w.ResetsAt.IsZero() {
			t := w.ResetsAt.UTC()
			reset = &t
		}
		out = append(out, RuntimeLimitWindow{BucketID: w.BucketID, BucketLabel: label, Slot: w.Slot, Kind: w.Kind, WindowMinutes: w.WindowMinutes, UsedPercent: w.UsedPercent, ResetsAt: reset, ObservedAt: w.ObservedAt.UTC(), Source: w.Source})
	}
	return out
}

// Nullable fields are required on the wire; only rebind may be omitted. Reason
// carries display text.
type WorkerReport struct {
	AppProcess      *localruntime.ProcessIdentity `json:"app_process"`
	Autocompact     any                           `json:"autocompact"`
	Adapter         string                        `json:"adapter"`
	State           string                        `json:"state"`
	SubState        *string                       `json:"sub_state"`
	Reason          *string                       `json:"reason"`
	ReasonDetail    *string                       `json:"reason_detail"`
	Model           *string                       `json:"model"`
	Effort          *string                       `json:"effort"`
	Context         *WorkerContext                `json:"context"`
	BackgroundTasks int                           `json:"background_tasks"`
	Limits          []RuntimeLimitWindow          `json:"limits"`
	ResumesAt       *string                       `json:"resumes_at"`
	RecoveringSince *string                       `json:"recovering_since"`
	Rebind          *WorkerRebind                 `json:"rebind,omitempty"`
}

type WorkerModelChoice struct {
	Model   string   `json:"model"`
	Efforts []string `json:"efforts"`
}

type WorkerCandidate struct {
	Conversation string `json:"conversation"`
	Title        string `json:"title"`
	Folder       string `json:"folder"`
}

type ActionCapabilities struct {
	Compact     bool `json:"compact"`
	StopTask    bool `json:"stop_task"`
	ChangeModel bool `json:"change_model"`
}
type AutocompactRange struct {
	Min int64 `json:"min"`
	Max int64 `json:"max"`
}
type AdapterCapabilities struct {
	Available         bool                `json:"available"`
	UnavailableReason string              `json:"unavailable_reason,omitempty"`
	Capabilities      ActionCapabilities  `json:"capabilities"`
	Autocompact       *AutocompactRange   `json:"autocompact,omitempty"`
	Adapter           string              `json:"adapter"`
	Models            []WorkerModelChoice `json:"models"`
	DefaultModel      *string             `json:"default_model"`
	DefaultEffort     *string             `json:"default_effort"`
	RemoveOptions     []string            `json:"remove_options"`
	Candidates        []WorkerCandidate   `json:"candidates"`
}

type HostCapabilityReport struct {
	DefaultFolder string                `json:"default_folder"`
	Adapters      []AdapterCapabilities `json:"adapters"`
}

type WorkerCommandResult struct {
	Outcome string          `json:"outcome"`
	Text    string          `json:"text"`
	Result  json.RawMessage `json:"result,omitempty"`
}

// PutWorkerReport sends the exact body already persisted by the actor before
// an in-flight remote commit. Do not marshal it again: retry requires identical
// request replay. This method never retries or decides whether to undo.
func (client *Client) PutWorkerReport(ctx context.Context, memberID string, body json.RawMessage) error {
	if !json.Valid(body) {
		return errors.New("invalid worker report JSON")
	}
	return client.request(ctx, http.MethodPut, "/v1/hosts/self/workers/"+url.PathEscape(memberID), body, http.StatusNoContent, nil)
}

func (client *Client) PutHostReport(ctx context.Context, report HostCapabilityReport) error {
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	return client.request(ctx, http.MethodPut, "/v1/hosts/self", body, http.StatusNoContent, nil)
}

func (client *Client) ListPendingHostCommands(ctx context.Context) ([]HostCommand, error) {
	var page struct {
		Items []HostCommand `json:"items"`
	}
	if err := client.request(ctx, http.MethodGet, "/v1/hosts/self/commands?state=pending", nil, http.StatusOK, &page); err != nil {
		return nil, err
	}
	if page.Items == nil {
		return nil, errors.New("Teamup returned no pending command list")
	}
	return page.Items, nil
}

func (client *Client) PostCommandResult(ctx context.Context, commandID string, result WorkerCommandResult) error {
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return client.request(ctx, http.MethodPost, "/v1/hosts/self/commands/"+url.PathEscape(commandID)+":result", body, http.StatusNoContent, nil)
}
