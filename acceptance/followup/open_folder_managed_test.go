//go:build acceptance && workerhost

package followup

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A managed Claude worker on the fake model (no model is called) keeps working
// after the person opens up their own state folder: the project and its parent
// are 0775, `.teamup` is made group- and world-readable with chmod -R go+rX,
// the room restarts, and a worker still takes mail and runs a turn. This is the
// path through the host, the session and worker records and the launch copy.
func TestOpenedStateFolderManagedWorkerTurn(t *testing.T) {
	h := newConfiguredManagedRealHostMode(t, nil, 0o775)
	f := h.f
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1000", "fetch_interval_ms", "2000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("fixture precondition: reload settings.json: %d\n%s", code, out)
	}
	c := h.create("own-folder-worker", "sonnet", "medium")
	h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second)
	h.waitState(c.MemberID, "running", 30*time.Second)
	person := f.sender()
	channel := f.channelID(person)

	before := f.post(person, channel, c.MemberID, "turn before opening the folder", nil)
	h.waitSeen(before.ID, c.MemberID, 60*time.Second)
	h.waitUserFrame("turn before opening the folder", 30*time.Second)

	f.down()
	loosened := openStateFolder(t, f.teamup())
	if loosened.files644 == 0 || loosened.dirs755 == 0 {
		t.Fatalf("fixture precondition: chmod -R go+rX left %d files at 0644 and %d folders at 0755", loosened.files644, loosened.dirs755)
	}
	f.up()
	person = f.sender()
	h.owner = f.operator()

	h.f.waitFor(60*time.Second, func() bool {
		w := h.worker(c.MemberID)
		return w != nil && (w.State == "running" || w.State == "stopped")
	}, "the worker listed again after the restart")
	if w := h.worker(c.MemberID); w.State == "stopped" {
		res := f.do(http.MethodPost, "/v1/workers/"+c.MemberID+"/commands", h.owner, map[string]any{"kind": "start", "args": map[string]any{}, "idempotency_key": "open-folder-start"})
		var admitted managedCommand
		res.decode(t, &admitted)
		if got := h.waitCommand(c.MemberID, admitted.CommandID, 40*time.Second); got.State != "done" {
			t.Fatalf("start after the restart ends done: %+v", got)
		}
	}
	h.waitState(c.MemberID, "running", 40*time.Second)

	after := f.post(person, channel, c.MemberID, "turn after opening the folder", nil)
	h.waitSeen(after.ID, c.MemberID, 60*time.Second)
	h.waitUserFrame("turn after opening the folder", 30*time.Second)

	// Nothing the room or the host wrote says the folder was refused.
	for _, root := range []string{filepath.Join(f.teamup(), "logs"), filepath.Join(f.teamup(), "data")} {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() || !strings.HasSuffix(path, ".log") {
				return nil
			}
			data, _ := os.ReadFile(path)
			for _, phrase := range []string{"unsafe", "group-writable", "world-writable", "writable by another", "belongs to another account", "owned by another"} {
				if strings.Contains(strings.ToLower(string(data)), phrase) {
					t.Errorf("%s says %q after the person opened their own folder", path, phrase)
				}
			}
			return nil
		})
	}
}

func (h *managedRealHost) waitSeen(messageID, member string, within time.Duration) {
	h.f.t.Helper()
	h.f.waitFor(within, func() bool {
		var doc struct {
			ReadState []struct {
				MemberID string  `json:"member_id"`
				SeenAt   *string `json:"seen_at"`
			} `json:"read_state"`
		}
		h.f.do(http.MethodGet, "/v1/messages/"+messageID, h.owner, nil).decode(h.f.t, &doc)
		for _, rs := range doc.ReadState {
			if rs.MemberID == member && rs.SeenAt != nil {
				return true
			}
		}
		return false
	}, "the worker's read_state to get seen_at for the mail")
}

// waitUserFrame waits for the fake model to have been given text in a user frame.
func (h *managedRealHost) waitUserFrame(text string, within time.Duration) {
	h.f.t.Helper()
	h.f.waitFor(within, func() bool {
		files, _ := filepath.Glob(filepath.Join(h.records, "user-*.json"))
		for _, file := range files {
			if data, err := os.ReadFile(file); err == nil && strings.Contains(string(data), text) {
				return true
			}
		}
		return false
	}, "the fake model to receive a turn containing "+text)
}

type openedFolder struct{ files644, dirs755 int }

// openStateFolder is `chmod -R go+rX` on root, and reports what it left.
func openStateFolder(t *testing.T, root string) openedFolder {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode().Perm()
		if mode&0o400 != 0 {
			mode |= 0o044
		}
		if d.IsDir() || mode&0o100 != 0 {
			mode |= 0o011
		}
		return os.Chmod(path, mode)
	})
	if err != nil {
		t.Fatal(err)
	}
	var out openedFolder
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if info, err := d.Info(); err == nil {
			switch {
			case d.IsDir() && info.Mode().Perm() == 0o755:
				out.dirs755++
			case info.Mode().IsRegular() && info.Mode().Perm() == 0o644:
				out.files644++
			}
		}
		return nil
	})
	return out
}
