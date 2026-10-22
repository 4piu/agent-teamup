//go:build acceptance

package opencode

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// C-1 (T-1): the owner adds an OpenCode worker with a model and the effort
// left on Default. It shows as managed and online, and answers a room message.
func TestC1AddAndTalk(t *testing.T) {
	r := newRoom(t, builds.candidate)
	w := r.mustSpawn(variantModel)
	r.expectManagedOnline(w, "C-1")
	token := r.ask(w, "c1")
	if !r.awaitReply(w, token, 120*time.Second) {
		t.Fatalf("C-1: the worker didn't answer a room message within 120 s: %s", compact(r.inspect(w), workerFields...))
	}
	t.Logf("C-1: the worker answered in the room")
}

// C-2 (D5): Default effort works for a model that lists no effort levels.
// (C-1 covers a model that lists them.)
func TestC2DefaultEffortWithoutLevels(t *testing.T) {
	r := newRoom(t, builds.candidate)
	w := r.mustSpawn(noVariantModel)
	r.expectManagedOnline(w, "C-2")
}

// C-3 (T-2, A1.5): change a worker's model to one with no effort levels, on
// Default. The change succeeds and the next reply comes from the new model.
func TestC3ChangeModel(t *testing.T) {
	r := newRoom(t, builds.candidate)
	w := r.mustSpawn(variantModel)
	r.expectManagedOnline(w, "C-3")
	inspect := r.inspect(w)
	command := r.invoke("worker.configure", map[string]any{"binding_id": w.bindingID, "expected_revision": inspect["revision"], "model": noVariantModel})
	if command["state"] != "succeeded" {
		t.Fatalf("C-3: changing the model to %s (Default effort) didn't succeed: %s", noVariantModel, compact(command, "state", "terminal_code", "terminal_summary"))
	}
	token := r.ask(w, "c3")
	if !r.awaitReply(w, token, 120*time.Second) {
		t.Fatalf("C-3: no reply after the model change: %s", compact(r.inspect(w), workerFields...))
	}
	settings, _ := r.inspect(w)["effective_settings"].(map[string]any)
	if settings["model"] != noVariantModel {
		t.Errorf("C-3: the worker runs %v after the change, not %s", settings["model"], noVariantModel)
	}
}

// C-4 (T-2): pause holds messages; Resume answers the held one exactly once.
// Resume after a plain release also works.
func TestC4PauseAndResume(t *testing.T) {
	r := newRoom(t, builds.candidate)
	w := r.mustSpawn(variantModel)
	r.expectManagedOnline(w, "C-4")
	inspect := r.inspect(w)
	command := r.invoke("controller.pause", map[string]any{"binding_id": w.bindingID, "expected_revision": inspect["revision"]})
	if command["state"] != "succeeded" {
		t.Fatalf("C-4: Pause didn't succeed: %s", compact(command, "state", "terminal_code", "terminal_summary"))
	}
	if !r.awaitWorker(w, 60*time.Second, func(record map[string]any) bool { return record["pause_state"] == "paused" }) {
		t.Fatalf("C-4: the worker isn't paused after 60 s: %s", compact(r.inspect(w), workerFields...))
	}
	token := r.ask(w, "c4held")
	time.Sleep(20 * time.Second)
	if n := r.replies(w, token); n != 0 {
		t.Fatalf("C-4: a paused worker answered %d times", n)
	}
	r.resume(w, "C-4 after pause")
	if !r.awaitReply(w, token, 120*time.Second) {
		t.Fatalf("C-4: the held message wasn't answered within 120 s of Resume: %s", compact(r.inspect(w), workerFields...))
	}
	time.Sleep(20 * time.Second)
	if n := r.replies(w, token); n != 1 {
		t.Errorf("C-4: the held message was answered %d times, not once", n)
	}
	// Resume after a plain release.
	inspect = r.inspect(w)
	command = r.invoke("controller.release", map[string]any{"binding_id": w.bindingID, "expected_revision": inspect["revision"]})
	if command["state"] != "succeeded" {
		t.Fatalf("C-4: release didn't succeed: %s", compact(command, "state", "terminal_code", "terminal_summary"))
	}
	r.resume(w, "C-4 after release")
	token = r.ask(w, "c4release")
	if !r.awaitReply(w, token, 120*time.Second) {
		t.Fatalf("C-4: no reply after Resume following a release: %s", compact(r.inspect(w), workerFields...))
	}
}

// C-5 (T-3, A1.3 as amended by A2 and A3.1): a start that can't connect to
// Teamup fails definitely. It leaves one visible failed entry, a failed worker
// with its member and nothing stuck starting, and the owner's Remove (the
// worker's removal, then the member's dismissal, as the Web UI does in one
// click) clears both. The connector is made to fail: the
// project's core refuses to run the OpenCode bridge for the length of the
// start (a broken connector install, which K4 tells the owner to reinstall).
// On the old build the start fails on its own, at the same step.
func TestC5StartThatCannotConnect(t *testing.T) {
	r := newRoom(t, builds.candidate)
	before := r.memberIDs()
	// An explicit effort, so the old build's start reaches the connect step.
	input := map[string]any{"harness_id": "opencode", "model": variantModel, "reasoning_effort": "high"}
	command := r.whileBridgeBroken(func() map[string]any { command, _ := r.spawnWith(input); return command })
	t.Logf("C-5: the start ended %s", compact(command, "state", "terminal_code", "terminal_summary"))
	if command["state"] != "failed" || command["terminal_code"] != "connect_failed" {
		t.Errorf("C-5: want a definite failed start (connect_failed), have %s", compact(command, "state", "terminal_code", "terminal_summary"))
	}
	r.expectOneFailedEntryThenRemove(before, "C-5")
}

// C-6 and C-7 (A1.2, A1.4): a project upgraded from the build that broke
// OpenCode starts. The failed attempts' leftovers can each be cleared in one
// step, the old plugin copy is replaced by the install, and a new worker
// starts. A stale plugin found at start is refused with K7, naming the
// bootstrap command.
func TestC6C7UpgradeFromBrokenBuild(t *testing.T) {
	r := newRoom(t, builds.base)
	before := r.memberIDs()
	// The owner's attempts set an effort, which reaches the connect step.
	command, _ := r.spawnWith(map[string]any{"harness_id": "opencode", "model": variantModel, "reasoning_effort": "high"})
	t.Logf("setup: the old build's start ended %s", compact(command, "state", "terminal_code", "terminal_summary"))
	oldPlugin := r.pluginFile()
	if len(oldPlugin) == 0 {
		t.Fatal("setup: the old build's start left no plugin file to upgrade")
	}
	leftoverBindings := r.bindingsIn("creating", "failed")
	leftoverMembers := r.newMembers(before)
	t.Logf("setup: leftovers %d bindings, %d members", len(leftoverBindings), len(leftoverMembers))

	r.upgrade(builds.candidate)

	t.Run("C-6 leftovers clear in one step each", func(t *testing.T) {
		defer r.use(t)()
		for _, binding := range leftoverBindings {
			id, _ := binding["binding_id"].(string)
			inspect := result(r.invoke("worker.inspect", map[string]any{"binding_id": id}))
			command := r.invoke("worker.remove", map[string]any{"binding_id": id, "expected_revision": inspect["revision"], "conversation": "keep"})
			if command["state"] != "succeeded" {
				t.Errorf("C-6: removing the stuck worker %s didn't succeed: %s", id, compact(command, "state", "terminal_code", "terminal_summary"))
			}
		}
		for _, id := range leftoverMembers {
			if out, err := r.run("chat", "dismiss", id, "--yes"); err != nil {
				t.Errorf("C-6: dismissing the leftover member %s didn't succeed: %v %s", id, err, truncate(out, 300))
			}
		}
		if stuck := r.bindingsIn("creating"); len(stuck) != 0 {
			t.Errorf("C-6: %d workers are still stuck starting after the clean-up", len(stuck))
		}
		for _, id := range r.newMembers(before) {
			t.Errorf("C-6: member %s from the failed attempt is still in the room: %s", id, compact(r.member(id), "name", "kind", "presence", "state"))
		}
	})
	t.Run("C-7 the install replaced the old plugin and a worker starts", func(t *testing.T) {
		defer r.use(t)()
		t.Logf("C-7: the install changed the plugin file: %v", !bytes.Equal(r.pluginFile(), oldPlugin))
		w := r.mustSpawn(variantModel)
		r.expectManagedOnline(w, "C-7")
	})
	t.Run("C-7 a stale plugin at start is refused with K7", func(t *testing.T) {
		defer r.use(t)()
		path := filepath.Join(r.path, ".opencode", "plugins", "teamup.js")
		current := r.pluginFile()
		if bytes.Equal(current, oldPlugin) {
			t.Skip("the old and new plugins are the same bytes: nothing stale to start with")
		}
		if err := os.WriteFile(path, oldPlugin, 0o644); err != nil {
			t.Fatal(err)
		}
		defer os.WriteFile(path, current, 0o644)
		members := r.memberIDs()
		creating := len(r.bindingsIn("creating"))
		command, _ := r.spawn(variantModel)
		summary, _ := command["terminal_summary"].(string)
		// A3.2: the reason names the real install command.
		if command["state"] != "failed" || !strings.Contains(summary, "teamup connector opencode install") {
			t.Errorf("C-7: a start with a stale plugin should be refused naming `teamup connector opencode install`: %s", compact(command, "state", "terminal_code", "terminal_summary"))
		}
		if !bytes.Equal(r.pluginFile(), oldPlugin) {
			t.Errorf("C-7: the start wrote into the project's plugin file (A1.2: only the install writes it)")
		}
		if len(r.bindingsIn("creating")) != creating {
			t.Errorf("C-7: the refused start left a worker stuck starting")
		}
		for _, id := range r.newMembers(members) {
			t.Errorf("C-7: the refused start left member %s: %s", id, compact(r.member(id), "name", "kind", "presence", "state"))
		}
	})
}

// C-8: the server restarts while the worker runs. It comes back, or plainly
// needs a restart, and the next message is answered.
func TestC8ServerRestart(t *testing.T) {
	r := newRoom(t, builds.candidate)
	w := r.mustSpawn(variantModel)
	r.expectManagedOnline(w, "C-8")
	r.mustCore("server", "down")
	r.mustCore("server", "up", "-d")
	ready := r.awaitWorker(w, 90*time.Second, func(record map[string]any) bool {
		return record["controller_state"] == "ready" && record["attachment_state"] == "online"
	})
	record := r.inspect(w)
	t.Logf("C-8: after the restart: %s", compact(record, workerFields...))
	if !ready {
		if record["recovery"] == nil && record["last_failure"] == nil {
			t.Errorf("C-8: the worker neither came back nor says why: %s", compact(record, workerFields...))
		}
		r.resume(w, "C-8")
	}
	token := r.ask(w, "c8")
	if !r.awaitReply(w, token, 120*time.Second) {
		t.Fatalf("C-8: no reply after the server restart: %s", compact(r.inspect(w), workerFields...))
	}
}

// expectManagedOnline: the binding is managed and ready, the room member is a
// managed agent and online.
func (r *room) expectManagedOnline(w worker, label string) {
	r.t.Helper()
	ok := r.awaitWorker(w, 60*time.Second, func(record map[string]any) bool {
		return record["binding_state"] == "managed" && record["controller_state"] == "ready" && record["attachment_state"] == "online"
	})
	if !ok {
		r.t.Fatalf("%s: the worker isn't managed, ready and online: %s", label, compact(r.inspect(w), workerFields...))
	}
	member := r.member(w.memberID)
	data := strings.ToLower(compact(member, "kind", "runtime", "presence", "state", "managed", "source"))
	if !strings.Contains(data, "managed") || !strings.Contains(data, "online") {
		r.t.Errorf("%s: the room shows the worker as %s, not a managed agent online", label, data)
	}
}

func (r *room) awaitWorker(w worker, limit time.Duration, done func(map[string]any) bool) bool {
	r.t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if done(r.inspect(w)) {
			return true
		}
		time.Sleep(2 * time.Second)
	}
	return false
}

// resume is the Resume action: controller.acquire, then wait for ready.
func (r *room) resume(w worker, label string) {
	r.t.Helper()
	inspect := r.inspect(w)
	command := r.invoke("controller.acquire", map[string]any{"binding_id": w.bindingID, "expected_revision": inspect["revision"]})
	if command["state"] != "succeeded" {
		r.t.Fatalf("%s: Resume didn't succeed: %s", label, compact(command, "state", "terminal_code", "terminal_summary"))
	}
	if !r.awaitWorker(w, 60*time.Second, func(record map[string]any) bool {
		return record["controller_state"] == "ready" && record["attachment_state"] == "online"
	}) {
		r.t.Fatalf("%s: not ready and online 60 s after Resume: %s", label, compact(r.inspect(w), workerFields...))
	}
}

func (r *room) memberIDs() map[string]bool {
	ids := map[string]bool{}
	for _, member := range r.members() {
		ids[memberID(member)] = true
	}
	return ids
}

func (r *room) newMembers(before map[string]bool) []string {
	var added []string
	for _, member := range r.members() {
		id := memberID(member)
		data := strings.ToLower(compact(member, "state", "membership", "dismissed"))
		if !before[id] && !strings.Contains(data, "dismissed") {
			added = append(added, id)
		}
	}
	return added
}

func (r *room) member(id string) map[string]any {
	for _, member := range r.members() {
		if memberID(member) == id {
			return member
		}
	}
	return nil
}

func (r *room) bindingsIn(states ...string) []map[string]any {
	var matched []map[string]any
	for _, binding := range r.bindings() {
		for _, state := range states {
			if binding["binding_state"] == state {
				matched = append(matched, binding)
			}
		}
	}
	return matched
}

// expectNothingLeftBehind: no worker stuck starting and no new member that
// isn't dismissed; a failed start shows as one removable failed worker.
func (r *room) expectNothingLeftBehind(before map[string]bool, label string) {
	r.t.Helper()
	if stuck := r.bindingsIn("creating"); len(stuck) != 0 {
		r.t.Errorf("%s: %d workers are left stuck starting: %s", label, len(stuck), compact(stuck[0], workerFields...))
	}
	for _, id := range r.newMembers(before) {
		r.t.Errorf("%s: the failed start left member %s in the room: %s", label, id, compact(r.member(id), "name", "kind", "presence", "state", "runtime"))
	}
	for _, binding := range r.bindingsIn("failed") {
		id, _ := binding["binding_id"].(string)
		inspect := result(r.invoke("worker.inspect", map[string]any{"binding_id": id}))
		command := r.invoke("worker.remove", map[string]any{"binding_id": id, "expected_revision": inspect["revision"], "conversation": "keep"})
		if command["state"] != "succeeded" {
			r.t.Errorf("%s: the failed start can't be removed in one step: %s", label, compact(command, "state", "terminal_code", "terminal_summary"))
		}
	}
}

// whileBridgeBroken runs start (a spawn request) and, once this room's
// OpenCode for it is running, swaps the project's core for a wrapper that
// refuses `connector opencode bridge`: the plugin's connector can't start, a
// broken connector install (K4 tells the owner to reinstall it). The CLI
// request and the server already run from the real executable. The core is
// restored when the request returns.
func (r *room) whileBridgeBroken(start func() map[string]any) map[string]any {
	r.t.Helper()
	core := filepath.Join(r.path, ".teamup", "bin", "teamup-core")
	saved := filepath.Join(r.root, "teamup-core.saved")
	swappedOnce := false
	before := map[int]bool{}
	for _, pid := range r.openCodePIDs() {
		before[pid] = true
	}
	done := make(chan map[string]any, 1)
	go func() { done <- start() }()
	swapped := false
	restore := func() {
		if swapped {
			_ = os.Remove(core)
			if err := os.Rename(saved, core); err != nil {
				r.t.Errorf("restore the project's core: %v", err)
			}
			swapped = false
		}
	}
	defer restore()
	for {
		select {
		case command := <-done:
			restore()
			if !swappedOnce {
				r.t.Errorf("C-5: the start returned before OpenCode ran, so the connector was never broken: %s", compact(command, "state", "terminal_code", "terminal_summary"))
			}
			return command
		case <-time.After(50 * time.Millisecond):
		}
		if swapped || swappedOnce {
			continue
		}
		for _, pid := range r.openCodePIDs() {
			if before[pid] {
				continue
			}
			if err := os.Rename(core, saved); err != nil {
				r.t.Fatal(err)
			}
			script := "#!/bin/sh\nif [ \"$1 $2 $3\" = \"connector opencode bridge\" ]; then echo 'acceptance: connector refused' >&2; exit 1; fi\nexec " + saved + " \"$@\"\n"
			if err := os.WriteFile(core, []byte(script), 0o755); err != nil {
				r.t.Fatal(err)
			}
			swapped, swappedOnce = true, true
			break
		}
	}
}

// use points the room's checks at a subtest until the returned function runs.
func (r *room) use(t *testing.T) func() {
	parent := r.t
	r.t = t
	return func() { r.t = parent }
}

// expectOneFailedEntryThenRemove: nothing stuck starting; exactly one failed
// worker, whose member is the only new member; then the owner's Remove clears
// the worker and the member, leaving neither.
func (r *room) expectOneFailedEntryThenRemove(before map[string]bool, label string) {
	r.t.Helper()
	if stuck := r.bindingsIn("creating"); len(stuck) != 0 {
		r.t.Errorf("%s: %d workers are left stuck starting: %s", label, len(stuck), compact(stuck[0], workerFields...))
	}
	failed := r.bindingsIn("failed")
	added := r.newMembers(before)
	if len(failed) != 1 {
		r.t.Fatalf("%s: want one failed worker, have %d", label, len(failed))
	}
	member, _ := failed[0]["member_id"].(string)
	if len(added) > 1 || (len(added) == 1 && added[0] != member) {
		r.t.Errorf("%s: new members %v, want at most the failed worker's member %q", label, added, member)
	}
	id, _ := failed[0]["binding_id"].(string)
	inspect := result(r.invoke("worker.inspect", map[string]any{"binding_id": id}))
	command := r.invoke("worker.remove", map[string]any{"binding_id": id, "expected_revision": inspect["revision"], "conversation": "keep"})
	if command["state"] != "succeeded" {
		r.t.Fatalf("%s: removing the failed worker didn't succeed: %s", label, compact(command, "state", "terminal_code", "terminal_summary"))
	}
	if member != "" && r.member(member) != nil {
		if out, err := r.run("chat", "dismiss", member, "--yes"); err != nil {
			r.t.Errorf("%s: dismissing the failed start's member didn't succeed: %v %s", label, err, truncate(out, 300))
		}
	}
	if left := r.bindingsIn("creating", "failed"); len(left) != 0 {
		r.t.Errorf("%s: after Remove, %d failed or stuck workers remain", label, len(left))
	}
	for _, id := range r.newMembers(before) {
		r.t.Errorf("%s: after Remove, member %s is still in the room: %s", label, id, compact(r.member(id), "name", "kind", "presence", "state"))
	}
}
