package copilotadapter

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

const quotaTimeout = 15 * time.Second

func startQuota(done <-chan struct{}, read func(context.Context) ([]adapter.LimitWindow, error), publish func(adapter.Event), failure func(error)) *usagepoll.Poller {
	cadence := usagepoll.Cadence{Interval: 15 * time.Minute, Timeout: quotaTimeout, MinSpacing: time.Minute}
	return usagepoll.StartWith(done, cadence, func(ctx context.Context) bool {
		windows, err := read(ctx)
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			publish(adapter.Event{Kind: adapter.Limits, Windows: windows})
		} else if failure != nil && ctx.Err() != context.Canceled {
			failure(err)
		}
		return true
	})
}

// readQuota makes one SDK server request. Its process group belongs to this
// read, and is stopped and reaped on every path, including a valid answer.
func readQuota(ctx context.Context, binary, project string) ([]adapter.LimitWindow, error) {
	const request = `{"jsonrpc":"2.0","id":1,"method":"account.getQuota","params":{}}`
	cmd := exec.CommandContext(ctx, binary, "--server", "--stdio")
	cmd.Dir = project
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	defer stdout.Close()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		_ = cmd.Cancel()
		_ = cmd.Wait()
	}()
	if _, err := fmt.Fprintf(stdin, "Content-Length: %d\r\n\r\n%s", len(request), request); err != nil {
		return nil, quotaTransportError(ctx, err)
	}
	result, err := quotaResponse(bufio.NewReader(stdout))
	if err != nil {
		return nil, quotaTransportError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return quotaWindows(result, time.Now().UTC())
}

func quotaTransportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("Copilot quota response: %w", err)
}

func quotaResponse(reader *bufio.Reader) (json.RawMessage, error) {
	for {
		body, err := readQuotaFrame(reader)
		if err != nil {
			return nil, err
		}
		var response struct {
			ID      json.RawMessage `json:"id"`
			JSONRPC string          `json:"jsonrpc"`
			Result  json.RawMessage `json:"result"`
			Error   *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(body, &response) != nil || response.JSONRPC != "2.0" {
			return nil, errors.New("invalid JSON-RPC envelope")
		}
		if string(response.ID) != "1" {
			continue
		}
		if response.Error != nil {
			return nil, fmt.Errorf("account.getQuota returned RPC error %d", response.Error.Code)
		}
		return response.Result, nil
	}
}

func readQuotaFrame(reader *bufio.Reader) ([]byte, error) {
	length := 0
	for {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return nil, err
		}
		header := strings.TrimSpace(string(line))
		if header == "" {
			break
		}
		name, value, _ := strings.Cut(header, ":")
		if strings.EqualFold(name, "Content-Length") {
			if length != 0 {
				return nil, errors.New("duplicate Content-Length")
			}
			length, err = strconv.Atoi(strings.TrimSpace(value))
			if err != nil || length <= 0 || length > 1<<20 {
				return nil, errors.New("invalid Content-Length")
			}
		}
	}
	if length == 0 {
		return nil, errors.New("missing Content-Length")
	}
	body := make([]byte, length)
	_, err := io.ReadFull(reader, body)
	return body, err
}

func quotaWindows(raw json.RawMessage, at time.Time) ([]adapter.LimitWindow, error) {
	var answer struct {
		Snapshots map[string]struct {
			Entitlement *float64        `json:"entitlementRequests"`
			Unlimited   *bool           `json:"isUnlimitedEntitlement"`
			Remaining   json.RawMessage `json:"remainingPercentage"`
			Reset       json.RawMessage `json:"resetDate"`
		} `json:"quotaSnapshots"`
	}
	if json.Unmarshal(raw, &answer) != nil || answer.Snapshots == nil {
		return nil, errors.New("invalid Copilot quota snapshots")
	}
	var windows []adapter.LimitWindow
	for slot, bucket := range answer.Snapshots {
		if bucket.Unlimited == nil || (!*bucket.Unlimited && bucket.Entitlement == nil) {
			return nil, fmt.Errorf("invalid Copilot entitlement for %q", slot)
		}
		if *bucket.Unlimited || *bucket.Entitlement <= 0 {
			continue
		}
		var remaining *float64
		var reset time.Time
		if json.Unmarshal(bucket.Remaining, &remaining) != nil || remaining == nil ||
			json.Unmarshal(bucket.Reset, &reset) != nil || reset.IsZero() {
			return nil, fmt.Errorf("invalid Copilot quota for %q", slot)
		}
		if !reset.After(at) {
			reset = time.Time{}
		}
		label := slot
		if slot == "premium_interactions" {
			label = "Premium requests"
		}
		windows = append(windows, adapter.LimitWindow{
			BucketID: "copilot", BucketLabel: label, Slot: slot, Kind: "other", WindowMinutes: 43200,
			UsedPercent: min(100, max(0, 100-*remaining)), ResetsAt: reset.UTC(),
			ObservedAt: at, Source: "copilot.quota",
		})
	}
	// WorkerReport accepts at most eight windows. Preserve the previous
	// reading when this answer cannot be published in full.
	if len(windows) > 8 {
		return nil, errors.New("Copilot quota exceeds the eight-window report bound")
	}
	slices.SortFunc(windows, func(a, b adapter.LimitWindow) int { return strings.Compare(a.Slot, b.Slot) })
	return windows, nil
}
