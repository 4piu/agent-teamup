package chat

import (
	"fmt"
	"testing"
)

// FU-2: no send is refused for rate. The default room admits 200 sends from
// one actor with no pause between them.
func TestSendHasNoRateLimit(t *testing.T) {
	room := newRoomFixture(t)
	for i := 0; i < 200; i++ {
		if _, err := room.repo.SendMessage(room.ctx, room.actor,
			basicMessageRequest(room, fmt.Sprintf("no-limit-%d", i), []string{room.boot.Human.ID})); err != nil {
			t.Fatalf("send %d refused: %v", i, err)
		}
	}
}
