package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// ValidateAutocompact checks the desired value against this adapter's latest
// range. SQL NULL represents the app's automatic limit.
func ValidateAutocompact(c adapter.Capabilities, app string, raw json.RawMessage) (*int64, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte(`"auto"`)) {
		return nil, nil
	}
	var number json.Number
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var input any
	if err := decoder.Decode(&input); err == nil {
		number, _ = input.(json.Number)
	}
	integer, ok := new(big.Rat).SetString(number.String())
	if !json.Valid(raw) || !ok || integer.Sign() <= 0 || !integer.IsInt() {
		return nil, errors.New("The auto-compact limit must be the app's default or a whole number of tokens.")
	}
	if c.Autocompact == nil {
		return nil, fmt.Errorf("%s doesn't let Teamup set when it compacts.", app)
	}
	if !integer.Num().IsInt64() || integer.Num().Int64() < c.Autocompact.Min || integer.Num().Int64() > c.Autocompact.Max {
		return nil, fmt.Errorf("The auto-compact limit for %s must be between %d and %d tokens.", app, c.Autocompact.Min, c.Autocompact.Max)
	}
	count := integer.Num().Int64()
	return &count, nil
}

func cloneInt64(p *int64) *int64 {
	if p == nil {
		return nil
	}
	n := *p
	return &n
}

func (a *Actor) changeAutocompact(ctx context.Context, c teamup.HostCommand) error {
	var args struct {
		Autocompact json.RawMessage `json:"autocompact"`
	}
	if err := json.Unmarshal(c.Args, &args); err != nil {
		return err
	}
	caps := adapter.Capabilities{Autocompact: a.autocompactRange}
	limit, err := ValidateAutocompact(caps, a.options.AppName, args.Autocompact)
	if err != nil {
		return a.recordRefusal(ctx, c, err.Error())
	}
	w := cloneWorker(a.worker)
	w.Autocompact = limit
	w.UpdatedAtUS = a.options.Now().UTC().UnixMicro()
	o := outcomeRecord{CommandID: c.ID, MemberID: c.MemberID, Outcome: "done", Text: "Applies when the worker next starts.", RecordedAtUS: w.UpdatedAtUS}
	// This command has no native effect. The setting and durable reply commit
	// together; a replay cannot apply the change again after a later command.
	if err := a.store.finish(ctx, &w, operationRecord{MemberID: c.MemberID, CommandID: c.ID}, o, false); err != nil {
		return err
	}
	a.worker = w
	a.reportOutcome(ctx, o)
	return nil
}

func adapterCapabilityRefusal(c adapter.Capabilities, app, kind string) string {
	switch {
	case kind == "compact" && !c.Compact:
		return app + " can't compact a conversation from Teamup."
	case kind == "stop_task" && !c.AbortTurn:
		return app + " can't stop a running task from Teamup."
	case kind == "change_model" && !c.ChangeModel:
		return app + " doesn't let Teamup change its model."
	}
	return ""
}

// capabilitiesForModel is capabilities for the read that words a failed start
// of a worker on model: an app that can wait for the model's provider to
// appear in its model list does so (host.md O-6).
func (a *Actor) capabilitiesForModel(ctx context.Context, model string) (adapter.Capabilities, error) {
	app, ok := a.app.(interface {
		CapabilitiesForModel(context.Context, string) (adapter.Capabilities, error)
	})
	if !ok {
		return a.capabilities(ctx)
	}
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	caps, err := app.CapabilitiesForModel(probe, model)
	if err == nil {
		err = probe.Err()
	}
	return caps, err
}

// Every command lookup shares the reporting path's native-read bound.
func (a *Actor) capabilities(ctx context.Context) (adapter.Capabilities, error) {
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	caps, err := a.app.Capabilities(probe)
	if err == nil {
		err = probe.Err()
	}
	return caps, err
}
