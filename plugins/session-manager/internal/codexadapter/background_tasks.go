package codexadapter

import (
	"encoding/json"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

// A binding owns one tracker. A root turn ending does not end the work it
// started, and a child's completion can arrive before the root's spawn result.
type backgroundTasks struct {
	commands     map[string]struct{}
	children     map[string]struct{}
	doneChildren map[string]struct{}
}

func (b *backgroundTasks) count() int {
	return len(b.commands) + len(b.children)
}

func (b *backgroundTasks) observe(event codex.Notification, root, thread string) {
	if thread == "" {
		return
	}
	if thread != root {
		if event.Method != "turn/completed" {
			return
		}
		var params struct {
			Turn codex.Turn `json:"turn"`
		}
		if json.Unmarshal(event.Params, &params) == nil && params.Turn.Terminal() {
			b.finishChild(thread)
		}
		return
	}
	if event.Method != "item/started" && event.Method != "item/completed" {
		return
	}
	var params struct {
		Item struct {
			Type            string   `json:"type"`
			ID              string   `json:"id"`
			Status          string   `json:"status"`
			Tool            string   `json:"tool"`
			ReceiverThreads []string `json:"receiverThreadIds"`
			Agents          map[string]struct {
				Status string `json:"status"`
			} `json:"agentsStates"`
		} `json:"item"`
	}
	if json.Unmarshal(event.Params, &params) != nil || params.Item.ID == "" {
		return
	}
	item := params.Item
	switch item.Type {
	case "commandExecution":
		if event.Method == "item/completed" {
			delete(b.commands, item.ID)
		} else if item.Status == "inProgress" {
			if b.commands == nil {
				b.commands = make(map[string]struct{})
			}
			b.commands[item.ID] = struct{}{}
		}
	case "collabAgentToolCall":
		if event.Method != "item/completed" || item.Tool != "spawnAgent" || item.Status != "completed" {
			return
		}
		for _, child := range item.ReceiverThreads {
			if child == "" || child == root {
				continue
			}
			switch item.Agents[child].Status {
			case "interrupted", "completed", "errored", "shutdown", "notFound":
				b.finishChild(child)
			default:
				if _, done := b.doneChildren[child]; !done {
					if b.children == nil {
						b.children = make(map[string]struct{})
					}
					b.children[child] = struct{}{}
				}
			}
		}
	}
}

func (b *backgroundTasks) finishChild(thread string) {
	if b.doneChildren == nil {
		b.doneChildren = make(map[string]struct{})
	}
	b.doneChildren[thread] = struct{}{}
	delete(b.children, thread)
}
