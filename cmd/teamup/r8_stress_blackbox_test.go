//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	r8StressProjects = 4
	r8CrashRounds    = 6
)

type r8ProjectRuntime struct {
	path, marker, projectID, socket, handle string
	pid                                     int
}

func TestR8MultiProjectCrashLoopAndResourceRecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process stress fixture")
	}
	harness := newRuntimeHarness(t)
	projects := make([]r8ProjectRuntime, r8StressProjects)
	for index := range projects {
		projects[index].path = harness.newProject(t, fmt.Sprintf("r8-stress-%d", index))
		projects[index].marker = fmt.Sprintf("r8-project-marker-%d", index)
		harness.deferDown(t, projects[index].path)
	}

	type startResult struct {
		index  int
		output string
		err    error
	}
	started := make(chan startResult, len(projects))
	var starters sync.WaitGroup
	for index := range projects {
		starters.Add(1)
		go func(index int) {
			defer starters.Done()
			output, err := harness.run(projects[index].path, nil, "server", "up", "-d")
			started <- startResult{index: index, output: output, err: err}
		}(index)
	}
	starters.Wait()
	close(started)
	for result := range started {
		if result.err != nil {
			t.Fatalf("start project %d: %v\n%s", result.index, result.err, result.output)
		}
		projects[result.index].pid = statusPID(t, result.output)
	}

	seenPIDs := make(map[int]bool)
	for index := range projects {
		status := externalStatus(t, harness, projects[index].path)
		projects[index].projectID, projects[index].socket, projects[index].pid = status.ProjectID, status.SocketPath, status.PID
		seenPIDs[status.PID] = true
		seedR8Project(t, &projects[index])
	}
	assertR8RuntimeIdentities(t, projects)

	for round := 0; round < r8CrashRounds; round++ {
		for index := range projects {
			oldPID, oldHandle := projects[index].pid, projects[index].handle
			otherPIDs := make(map[int]int)
			for other := range projects {
				if other != index {
					otherPIDs[other] = projects[other].pid
				}
			}
			if err := syscall.Kill(oldPID, syscall.SIGKILL); err != nil {
				t.Fatalf("round %d kill project %d: %v", round, index, err)
			}
			waitForProcessExit(t, oldPID)
			output := harness.mustRun(t, projects[index].path, "server", "up", "-d")
			newPID := statusPID(t, output)
			if newPID == oldPID || seenPIDs[newPID] {
				t.Fatalf("round %d project %d reused PID %d", round, index, newPID)
			}
			seenPIDs[newPID] = true
			status := externalStatus(t, harness, projects[index].path)
			if status.ProjectID != projects[index].projectID || status.PID != newPID {
				t.Fatalf("round %d project %d identity changed: %#v", round, index, status)
			}
			projects[index].pid, projects[index].socket = newPID, status.SocketPath
			client := newExternalAPIClient(status.SocketPath)
			code, _ := client.request(t, http.MethodGet, "/v1/project", "", oldHandle, nil)
			if code != http.StatusUnauthorized {
				t.Fatalf("round %d project %d old handle status=%d", round, index, code)
			}
			projects[index].handle, _ = externalOperator(t, client, true)
			assertR8ProjectHistory(t, client, projects[index].handle, projects, index)

			for other, wantPID := range otherPIDs {
				otherStatus := externalStatus(t, harness, projects[other].path)
				if otherStatus.PID != wantPID {
					t.Fatalf("round %d project %d crash changed project %d PID: %d -> %d",
						round, index, other, wantPID, otherStatus.PID)
				}
			}
			assertR8RuntimeIdentities(t, projects)
		}
	}

	target := &projects[0]
	baselineFDs := r8ProcEntryCount(t, target.pid, "fd")
	client := newExternalAPIClient(target.socket)
	for index := 0; index < 200; index++ {
		code, body := client.request(t, http.MethodGet, "/v1/project", "", target.handle, nil)
		if code != http.StatusOK || !bytes.Contains(body, []byte(target.projectID)) {
			t.Fatalf("health request %d status=%d body=%s", index, code, body)
		}
	}
	target.handle, _ = externalOperator(t, client, true)
	for index := 0; index < 32; index++ {
		openAndCloseR8SSE(t, client, target.handle)
	}
	fdCount := waitR8FDRecovery(t, target.pid, baselineFDs+4)
	threadCount := r8ProcEntryCount(t, target.pid, "task")
	if fdCount > 32 || threadCount > 32 {
		t.Fatalf("server resources after churn: fds=%d threads=%d", fdCount, threadCount)
	}

	for index := range projects {
		pid := projects[index].pid
		harness.mustRun(t, projects[index].path, "server", "down", "--force")
		waitForProcessExit(t, pid)
	}
	for pid := range seenPIDs {
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); !os.IsNotExist(err) {
			t.Fatalf("observed server PID %d remains after final shutdown: %v", pid, err)
		}
	}
}

func seedR8Project(t *testing.T, runtime *r8ProjectRuntime) {
	t.Helper()
	client := newExternalAPIClient(runtime.socket)
	handle, memberID := externalOperator(t, client, true)
	code, channelBody := client.request(t, http.MethodGet, "/v1/channels", "", handle, nil)
	var channels struct {
		Channels []struct {
			ID string `json:"id"`
		} `json:"channels"`
	}
	if code != http.StatusOK || json.Unmarshal(channelBody, &channels) != nil || len(channels.Channels) != 1 {
		t.Fatalf("seed channels status=%d body=%s", code, channelBody)
	}
	body := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"importance":"normal","content":{"format":"text/plain","text":%q}}`,
		channels.Channels[0].ID, memberID, runtime.marker)
	code, response := client.request(t, http.MethodPost, "/v1/messages", body, handle,
		map[string]string{"Idempotency-Key": "r8-project-seed"})
	if code != http.StatusCreated {
		t.Fatalf("seed message status=%d body=%s", code, response)
	}
	runtime.handle = handle
}

func assertR8ProjectHistory(t *testing.T, client *externalAPIClient, handle string, projects []r8ProjectRuntime, owner int) {
	t.Helper()
	code, body := client.request(t, http.MethodGet, "/v1/messages?limit=100", "", handle, nil)
	if code != http.StatusOK || !bytes.Contains(body, []byte(projects[owner].marker)) {
		t.Fatalf("project %d history status=%d body=%s", owner, code, body)
	}
	for index := range projects {
		if index != owner && bytes.Contains(body, []byte(projects[index].marker)) {
			t.Fatalf("project %d history contains project %d marker", owner, index)
		}
	}
}

func assertR8RuntimeIdentities(t *testing.T, projects []r8ProjectRuntime) {
	t.Helper()
	pids, sockets, projectIDs := map[int]bool{}, map[string]bool{}, map[string]bool{}
	for index, runtime := range projects {
		if runtime.pid <= 0 || runtime.socket == "" || runtime.projectID == "" {
			t.Fatalf("project %d has incomplete runtime identity: %#v", index, runtime)
		}
		if pids[runtime.pid] || sockets[runtime.socket] || projectIDs[runtime.projectID] {
			t.Fatalf("projects share runtime identity at index %d: %#v", index, runtime)
		}
		pids[runtime.pid], sockets[runtime.socket], projectIDs[runtime.projectID] = true, true, true
	}
}

func openAndCloseR8SSE(t *testing.T, client *externalAPIClient, handle string) {
	t.Helper()
	code, snapshotBody := client.request(t, http.MethodGet, "/v1/snapshot", "", handle, nil)
	var snapshot struct {
		ThroughSequence int64 `json:"through_sequence"`
	}
	if code != http.StatusOK || json.Unmarshal(snapshotBody, &snapshot) != nil {
		t.Fatalf("SSE preflight snapshot status=%d body=%s", code, snapshotBody)
	}
	deadline := time.Now().Add(time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		request, err := http.NewRequestWithContext(ctx, http.MethodGet,
			fmt.Sprintf("http://teamup.local/v1/events?after_sequence=%d", snapshot.ThroughSequence), nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "TeamupSession "+handle)
		request.Header.Set("Accept", "text/event-stream")
		response, err := client.http.Do(request)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if response.StatusCode == http.StatusTooManyRequests {
			_ = response.Body.Close()
			cancel()
			if time.Now().After(deadline) {
				t.Fatal("SSE registration did not recover after the preceding stream closed")
			}
			time.Sleep(5 * time.Millisecond)
			continue
		}
		reader := bufio.NewReader(response.Body)
		var event strings.Builder
		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil {
				_ = response.Body.Close()
				cancel()
				t.Fatalf("read SSE snapshot: %v; status=%d headers=%v partial=%q", readErr,
					response.StatusCode, response.Header, event.String()+line)
			}
			event.WriteString(line)
			if line == "\n" {
				break
			}
		}
		if response.StatusCode != http.StatusOK || !strings.Contains(event.String(), "event: live.snapshot") {
			_ = response.Body.Close()
			cancel()
			t.Fatalf("SSE bootstrap status=%d event=%q", response.StatusCode, event.String())
		}
		if err := response.Body.Close(); err != nil {
			cancel()
			t.Fatal(err)
		}
		cancel()
		return
	}
}

func r8ProcEntryCount(t *testing.T, pid int, child string) int {
	t.Helper()
	entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/%s", pid, child))
	if err != nil {
		t.Fatalf("read /proc/%d/%s: %v", pid, child, err)
	}
	return len(entries)
}

func waitR8FDRecovery(t *testing.T, pid, maximum int) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	last := 0
	for time.Now().Before(deadline) {
		last = r8ProcEntryCount(t, pid, "fd")
		if last <= maximum {
			return last
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server %d retained %d file descriptors; want <= %d", pid, last, maximum)
	return 0
}
