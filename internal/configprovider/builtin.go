package configprovider

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/project"
)

// BuiltInRoomInstructions is the room instructions text Teamup ships. `teamup
// init` writes it into a new room's configuration folder; after that the file
// is the user's. Server start never writes it: a missing file is no
// instructions.
const BuiltInRoomInstructions = `A message can reach each agent you address and cost that agent a model turn. So:
1. Send only assignments, results, decisions, blockers, or questions that need an answer.
2. Lead with the outcome and keep it short. Point to evidence by path or ID; don't paste logs.
3. Address only the members who must act.
4. One message per decision or result; combine related points.
5. No thanks, "agreed", "received" or "standing by" replies.
6. Use priority only when a delay would cause harm.
7. Wait for new mail to arrive; don't keep checking the inbox.
8. Read a full message only when the excerpt isn't enough.
9. Continue authorized work without asking again. Report failures and needed handoffs.
10. If you have persistent memory for this room, save the newest revision of these rules there, replacing only this room's older copy.
11. Answer every request addressed to you once, done or blocked, before you stop, as a reply to that request.
12. When you need an answer by a certain time, set reply_by on the request.
13. Send a decision question to the member who owns that decision, with related questions in the same message.`

// WriteBuiltInRoomInstructions creates the folder (0700) and room.md (0600) with
// the built-in text. A file that exists is never touched. The caller holds the
// lifecycle lock.
func WriteBuiltInRoomInstructions(root string) error {
	return writeBuiltInRoomInstructions(root, strings.NewReader(BuiltInRoomInstructions))
}

func writeBuiltInRoomInstructions(root string, text io.Reader) error {
	path := filepath.Join(root, filepath.FromSlash(roomInstrFile))
	dir := filepath.Dir(path)
	for _, folder := range []string{root, dir} {
		if err := project.MakePrivateDirectoryIfAbsent(folder); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := project.CreatePrivateTemp(dir, ".room.md.tmp-")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)

	_, writeErr := io.Copy(file, text)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("write the built-in room instructions: %w", err)
	}
	if err := os.Link(temporary, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return fmt.Errorf("publish the built-in room instructions: %w", err)
	}
	return syncDir(dir)
}
