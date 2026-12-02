package cli

import (
	"context"
	"encoding/json"
	"net/http"
)

// RoomAgentCounts mirrors the terminal menu's Home counts using passive
// requests to the already verified server.
func RoomAgentCounts(ctx context.Context, socket string) (total, online, needsYou int, err error) {
	client := newChatAPIClient(socket, chatIntentPassive)
	defer client.close()
	session, err := client.bootstrap(ctx, false)
	if err != nil {
		return 0, 0, 0, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), chatRequestTimeout)
		defer cancel()
		_ = client.closeSession(closeCtx, session)
	}()

	var roster struct {
		Members []workerMember `json:"members"`
	}
	data, _, err := client.request(ctx, http.MethodGet, "/v1/members", nil, session.Handle, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	if err := json.Unmarshal(data, &roster); err != nil {
		return 0, 0, 0, err
	}

	var reportedNeeds []string
	for _, member := range roster.Members {
		if member.Kind != "agent" || member.Membership == "dismissed" {
			continue
		}
		total++
		if member.Presence == "online" {
			online++
		}
		if member.Worker != nil && member.Worker.State == "needs_you" {
			reportedNeeds = append(reportedNeeds, member.Worker.HostID)
		}
	}
	if len(reportedNeeds) == 0 {
		return total, online, 0, nil
	}

	var hosts struct {
		Hosts []workerHost `json:"hosts"`
	}
	data, _, err = client.request(ctx, http.MethodGet, "/v1/hosts", nil, session.Handle, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	if err := json.Unmarshal(data, &hosts); err != nil {
		return 0, 0, 0, err
	}
	connected := make(map[string]bool, len(hosts.Hosts))
	for _, host := range hosts.Hosts {
		connected[host.HostID] = true
	}
	for _, hostID := range reportedNeeds {
		if connected[hostID] {
			needsYou++
		}
	}
	return total, online, needsYou, nil
}
