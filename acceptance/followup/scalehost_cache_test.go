//go:build acceptance && p6one

package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A-2: the same physical 2GiB / 2000-file population and 30 running workers.
// Syscall evidence belongs to the host, not to a simulated cache or scanner.
func TestSCALEHOSTA2OnlyFiveChangedTranscriptHeadsReadDuringHour(t *testing.T) {
	template, err := filepath.Abs("scalehost-files-observer.py.in")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FU_HEARTBEAT_OBSERVER", template)
	if os.Getenv("FU_HEARTBEAT_STRACE") == "" {
		t.Fatal("fixture requires owned FU_HEARTBEAT_STRACE")
	}
	h := scaleHost(t, true, false)
	for i := 0; i < 30; i++ {
		c := h.create(fmt.Sprintf("cache-%02d", i), "sonnet", "medium")
		if got := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); got.State != "done" {
			t.Fatal(got)
		}
		h.waitState(c.MemberID, "running", 30*time.Second)
	}
	time.Sleep(200 * time.Millisecond) // allow the observer to flush the completed startup read
	rows := func() []struct {
		At    int64  `json:"at_us"`
		Path  string `json:"path"`
		Bytes int64  `json:"bytes"`
	} {
		raw, e := os.ReadFile(filepath.Join(h.f.root, "file-reads.jsonl"))
		if e != nil {
			t.Fatal(e)
		}
		var out []struct {
			At    int64  `json:"at_us"`
			Path  string `json:"path"`
			Bytes int64  `json:"bytes"`
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if line == "" {
				continue
			}
			var row struct {
				At    int64  `json:"at_us"`
				Path  string `json:"path"`
				Bytes int64  `json:"bytes"`
			}
			if e = json.Unmarshal([]byte(line), &row); e != nil {
				t.Fatal(e)
			}
			out = append(out, row)
		}
		return out
	}
	prior := rows()
	if len(prior) == 0 {
		t.Fatal("fixture must observe actual initial transcript reads before measuring cache")
	}
	baseline := len(prior)
	changed := map[string]bool{}
	dir := filepath.Join(h.f.root, "home", ".claude", "projects", "scale")
	for i := 1995; i < 2000; i++ {
		p := filepath.Join(dir, fmt.Sprintf("00000000-0000-4000-8000-%012d.jsonl", i))
		f, e := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0600)
		if e != nil {
			t.Fatal(e)
		}
		_, e = f.WriteString("{\"type\":\"progress\"}\n")
		f.Close()
		if e != nil {
			t.Fatal(e)
		}
		at := time.Now().Add(time.Duration(i-1995) * time.Millisecond)
		if e = os.Chtimes(p, at, at); e != nil {
			t.Fatal(e)
		}
		changed[p] = true
	}
	start := time.Now()
	observed := map[string]int64{}
	for time.Since(start) < 10*time.Minute {
		time.Sleep(time.Second)
		all := rows()
		observed = map[string]int64{}
		for _, r := range all[baseline:] {
			if !strings.HasPrefix(r.Path, dir+string(os.PathSeparator)) || r.Bytes == 0 {
				continue
			}
			if !changed[r.Path] {
				t.Fatalf("A-2 unchanged transcript read beyond metadata: %s bytes=%d elapsed=%s", r.Path, r.Bytes, time.Since(start))
			}
			observed[r.Path] += r.Bytes
			if observed[r.Path] > 1<<20 {
				t.Fatalf("A-2 changed transcript exceeds 1MiB head bound: %s bytes=%d", r.Path, observed[r.Path])
			}
		}
		// Read report order independently from the source's mtimes.
		var doc struct {
			Hosts []struct {
				Report struct {
					Adapters []struct {
						Adapter    string `json:"adapter"`
						Candidates []struct {
							Conversation string `json:"conversation"`
						} `json:"candidates"`
					} `json:"adapters"`
				} `json:"report"`
			} `json:"hosts"`
		}
		h.f.do(http.MethodGet, "/v1/hosts", h.owner, nil).decode(t, &doc)
		for _, host := range doc.Hosts {
			for _, app := range host.Report.Adapters {
				if app.Adapter != "claude-stream-json" {
					continue
				}
				if len(app.Candidates) > 200 {
					t.Fatalf("Claude candidates=%d >200", len(app.Candidates))
				}
				var previous time.Time
				var previousPath string
				for _, c := range app.Candidates {
					p := filepath.Join(dir, c.Conversation+".jsonl")
					info, e := os.Stat(p)
					if os.IsNotExist(e) {
						continue
					}
					if e != nil {
						t.Fatal(e)
					}
					if !previous.IsZero() && (info.ModTime().After(previous) || (info.ModTime().Equal(previous) && p < previousPath)) {
						t.Fatalf("report is not newest mtime/path order at %s", p)
					}
					previous = info.ModTime()
					previousPath = p
				}
			}
		}
	}
	if len(observed) != 5 {
		t.Fatalf("ten minutes must observe all five changed heads at background refresh: got=%v", observed)
	}
}
