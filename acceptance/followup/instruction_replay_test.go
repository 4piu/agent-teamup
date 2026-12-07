//go:build acceptance && addressedmail

package followup

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

type c37ProcessPort struct {
	*standIn
	dir string
}

func (p *c37ProcessPort) Submit(ctx context.Context, prompt connectorchat.Prompt, urgent bool) localroom.DeliveryResult {
	result := p.standIn.Submit(ctx, prompt, urgent)
	file, err := os.OpenFile(filepath.Join(p.dir, "prompts.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: err}
	}
	err = json.NewEncoder(file).Encode(prompt)
	if err == nil {
		err = file.Sync()
	}
	_ = file.Close()
	if err != nil {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: err}
	}
	if _, err := os.Stat(filepath.Join(p.dir, "hold")); err == nil {
		// Record a real native intake, but withhold the accepting result so
		// the process can be killed in the persisted handover window.
		<-ctx.Done()
		return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
	}
	return result
}

// Child process entry only; the parent selects it explicitly. The same
// real connector implementation runs before and after SIGKILL; only its
// Model-free native boundary is controlled.
func TestInstructionHandoverConnectorChild(t *testing.T) {
	project, dir := os.Getenv("INSTRUCTION_REPLAY_PROJECT"), os.Getenv("INSTRUCTION_REPLAY_STATE")
	if project == "" || dir == "" {
		t.Skip("fixture child entry")
	}
	options := localroom.Options{ProjectRoot: project, Subject: "123e4567-e89b-12d3-a456-426614174037", Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture", DisplayPrefix: "Replay", Description: "Killed connector fixture"}}
	ctx := context.Background()
	joined, err := localroom.Enroll(ctx, options, "rules-process-join")
	if err != nil || joined.Outcome != localroom.JoinEnrolled {
		t.Fatalf("enroll: %v outcome=%s", err, joined.Outcome)
	}
	room, err := localroom.New(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer room.Close(ctx)
	if err := room.StartDelivery(&c37ProcessPort{standIn: newStandIn(), dir: dir}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ready"), []byte(room.Attachment().MemberID), 0600); err != nil {
		t.Fatal(err)
	}
	select {} // parent owns and terminates this process; no graceful close on kill
}

// deferred integration arm: instruction notices can replay
// At most once after a killed uncertain handover, and never after acceptance.
func TestInstructionsReplayAfterConnectorKill(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("fixture config: %d %s", code, out)
	}
	dir := filepath.Join(f.root, "connector-state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	start := func() (*exec.Cmd, func()) {
		t.Helper()
		_ = os.Remove(filepath.Join(dir, "ready"))
		out, err := os.OpenFile(filepath.Join(dir, "child.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestInstructionHandoverConnectorChild$", "-test.timeout=90s")
		cmd.Dir, cmd.Env = f.project, append(f.env, "INSTRUCTION_REPLAY_PROJECT="+f.project, "INSTRUCTION_REPLAY_STATE="+dir)
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			_ = out.Close()
			t.Fatal(err)
		}
		var once sync.Once
		stop := func() { once.Do(func() { _ = cmd.Process.Kill(); _ = cmd.Wait(); _ = out.Close() }) }
		t.Cleanup(stop)
		f.waitFor(15*time.Second, func() bool { b, err := os.ReadFile(filepath.Join(dir, "ready")); return err == nil && len(b) > 0 }, "connector child ready")
		return cmd, stop
	}
	_, killFirst := start()
	member, err := os.ReadFile(filepath.Join(dir, "ready"))
	if err != nil {
		t.Fatal(err)
	}
	person := f.sender()
	channel := f.channelID(f.operator())
	second := f.liveChannel(f.operator(), "rules-second")
	f.liveCohort(f.operator(), second, string(member))
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.teamup(), "data", "room.sqlite3")+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	record := func() connectorchat.DeliveryRecord {
		var body []byte
		if err := db.QueryRow("SELECT body FROM client_records WHERE member_id=?", string(member)).Scan(&body); err != nil {
			return connectorchat.DeliveryRecord{}
		}
		var r connectorchat.DeliveryRecord
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	prompts := func() []connectorchat.Prompt {
		data, err := os.ReadFile(filepath.Join(dir, "prompts.jsonl"))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var out []connectorchat.Prompt
		for _, line := range strings.Split(string(data), "\n") {
			if line == "" {
				continue
			}
			var p connectorchat.Prompt
			if json.Unmarshal([]byte(line), &p) == nil {
				out = append(out, p)
			}
		}
		return out
	}
	f.post(person, channel, string(member), "rules-prime", nil)
	primeThrough := f.through(person)
	f.waitFor(15*time.Second, func() bool { r := record(); return r.Batch == nil && r.DeliveredThrough >= primeThrough }, "initial landing accepted")
	if err := os.WriteFile(filepath.Join(dir, "hold"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/room/instructions", "/v1/channels/" + channel + "/instructions", "/v1/channels/" + second + "/instructions"} {
		var current struct {
			Revision int64 `json:"revision"`
		}
		f.do(http.MethodGet, path, person, nil).decode(t, &current)
		if res := f.do(http.MethodPut, path, f.operator(), map[string]any{"expected_revision": current.Revision, "text": "Instruction changed " + path}); res.Status >= 300 {
			t.Fatalf("instructions: %d %s", res.Status, res.Body)
		}
	}
	instructionThrough := f.through(person)
	time.Sleep(3 * time.Second)
	if n := len(prompts()); n != 1 {
		t.Fatalf("instruction changes alone landed: %d prompts, want only initial mail", n)
	}
	f.post(person, channel, string(member), "rules-changed", nil)
	changedThrough := f.through(person)
	f.waitFor(15*time.Second, func() bool { return len(prompts()) >= 2 && record().Batch != nil }, "uncertain instruction handover recorded before kill")
	first := prompts()[1].Text
	lines := regexp.MustCompile(`Instructions changed \((room|#\S+) revision \d+\)\. Read them with read_instructions\.`)
	announcements := lines.FindAllString(first, -1)
	if len(announcements) != 3 || !strings.Contains(announcements[0], "(room revision") || !strings.Contains(announcements[2], "(#rules-second revision") || strings.Index(first, "rules-changed") < strings.LastIndex(first, announcements[len(announcements)-1]) {
		t.Fatalf("three notices in change order before mail: %s", first)
	}
	killFirst()
	if err := os.Remove(filepath.Join(dir, "hold")); err != nil {
		t.Fatal(err)
	}
	_, _ = start()
	f.waitFor(20*time.Second, func() bool {
		r := record()
		return len(prompts()) >= 3 && r.Batch == nil && r.InstructionsThrough >= instructionThrough && r.DeliveredThrough >= changedThrough
	}, "replayed landing accepted with advanced instructions watermark")
	replay := prompts()[2].Text
	for _, notice := range announcements {
		if strings.Count(replay, notice) != 1 {
			t.Errorf("one replay of each notice: want %q once in %s", notice, replay)
		}
	}
	if !strings.Contains(replay, "rules-changed") {
		t.Errorf("replay retains message: %s", replay)
	}
	f.post(person, channel, string(member), "rules-after-accept", nil)
	afterThrough := f.through(person)
	f.waitFor(15*time.Second, func() bool {
		r := record()
		return len(prompts()) >= 4 && r.Batch == nil && r.DeliveredThrough >= afterThrough
	}, "next mail accepted")
	for i, p := range prompts()[3:] {
		if lines.MatchString(p.Text) {
			t.Errorf("instructions reannounced after acceptance at landing %d: %s", i+3, p.Text)
		}
	}
	t.Log("3 instruction notices before kill, one replay each, none after accepted landing")
}
