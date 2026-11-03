package hostservice

import (
	"context"
	"errors"
	"log"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// candidateReportClient is the single wire-report boundary for initial connect,
// reconnect and refresh. Keep the full source report intact for heartbeat retry.
// All methods run on the host's service loop.
type candidateReportClient struct {
	Client
	omitted map[[2]string]bool
	pending bool
}

func candidateTitle(value string) string {
	var out strings.Builder
	space := false
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			space = out.Len() > 0
			continue
		}
		if space {
			out.WriteByte(' ')
			space = false
		}
		out.WriteRune(r)
	}
	text := out.String()
	if utf8.RuneCountInString(text) > 256 {
		return string([]rune(text)[:255]) + "…"
	}
	return text
}

func (c *candidateReportClient) build(report teamup.HostCapabilityReport) teamup.HostCapabilityReport {
	report.Adapters = append([]teamup.AdapterCapabilities(nil), report.Adapters...)
	for i := range report.Adapters {
		a := &report.Adapters[i]
		candidates := make([]teamup.WorkerCandidate, 0, len(a.Candidates))
		for _, row := range a.Candidates {
			field := ""
			if !utf8.ValidString(row.Conversation) || utf8.RuneCountInString(row.Conversation) > 256 {
				field = "conversation ID"
			} else if !utf8.ValidString(row.Folder) || utf8.RuneCountInString(row.Folder) > 4096 {
				field = "folder"
			}
			if field != "" {
				// Both identity fields can fail; one omission diagnostic per native
				// candidate per host start, independent of the heartbeat count.
				key := [2]string{a.Adapter, row.Conversation}
				if !c.omitted[key] {
					if c.omitted == nil {
						c.omitted = make(map[[2]string]bool)
					}
					c.omitted[key] = true
					prefix := []rune(row.Conversation)
					if len(prefix) > 16 {
						prefix = prefix[:16]
					}
					log.Printf("Left out %s conversation %s…: its %s is too long.", appName(a.Adapter), string(prefix), field)
				}
				continue
			}
			row.Title = candidateTitle(row.Title)
			candidates = append(candidates, row)
		}
		a.Candidates = candidates
	}
	return report
}

// candidateRefusal recognizes only the committed core's field-path error,
// never unrelated HTTP failures or a similarly named field elsewhere.
func candidateRefusal(err error, count int) (int, bool) {
	var response *teamup.ResponseError
	if !errors.As(err, &response) || response.Status != 400 || response.Code != "invalid_request" {
		return 0, false
	}
	field, ok := strings.CutSuffix(response.Message, " is invalid")
	if !ok {
		return 0, false
	}
	parts := strings.Split(field, ".")
	if len(parts) < 3 || parts[0] != "adapters" || parts[2] != "candidates" {
		return 0, false
	}
	i, err := strconv.Atoi(parts[1])
	return i, err == nil && i >= 0 && i < count && strconv.Itoa(i) == parts[1]
}

func (c *candidateReportClient) PutHostReport(ctx context.Context, report teamup.HostCapabilityReport) error {
	wire := c.build(report)
	c.pending = false
	for {
		err := c.Client.PutHostReport(ctx, wire)
		i, candidate := candidateRefusal(err, len(wire.Adapters))
		if !candidate {
			if c.pending && err != nil {
				// Once a candidate refusal has been contained, failure to send
				// its fallback must not turn it into a host startup failure.
				log.Printf("Host capability report failed: %v", err)
				return nil
			}
			return err
		}
		c.pending = true
		a := &wire.Adapters[i]
		var response *teamup.ResponseError
		errors.As(err, &response)
		log.Printf("%s's conversation list was refused: %s. Adding existing %s conversations is unavailable until it works.", appName(a.Adapter), response.Message, appName(a.Adapter))
		if len(a.Candidates) == 0 {
			// A broken peer may even refuse the empty list. Do not spin or
			// terminate workers; retry the full report at the next heartbeat.
			return nil
		}
		a.Candidates = []teamup.WorkerCandidate{}
	}
}
