package localroom

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"net/http"
)

// setConnected never marks a fenced room connected: a late response that
// completes after Close or a terminal fence must not resurrect it.
func (room *Room) setConnected(value bool) {
	room.mu.Lock()
	if !(value && room.closed) {
		room.connected = value
		if value {
			room.connectionState = connectionConnected
		} else {
			room.connectionState = connectionReconnecting
		}
	}
	room.mu.Unlock()
}

// setEventsConnected changes event-stream truth only for the session that
// made the observation. A predecessor stream can finish after a replacement
// has opened and must not overwrite the replacement's state.
func (room *Room) setEventsConnected(generation uint64, value bool) {
	room.mu.Lock()
	if !room.closed && room.session.generation == generation {
		room.eventsConnected = value
		if value {
			room.eventsGeneration = generation
		} else {
			room.eventsGeneration = 0
		}
	}
	room.mu.Unlock()
}

func (room *Room) bootstrap(parent context.Context) (*http.Client, connectorchat.BootstrapResponse, error) {
	return room.bootstrapOnce(parent)
}
