package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const versionTimeout = 30 * time.Second

type harnessVersionCheck struct {
	name    string
	command []string
}

type versionCommand func(context.Context, []string) ([]byte, error)

func runVersionCommand(ctx context.Context, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	if errors.Is(cmd.Err, exec.ErrNotFound) {
		// LookPath also returns ErrNotFound for matching files it cannot execute.
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			path := filepath.Join(dir, args[0])
			if _, err := os.Lstat(path); err == nil {
				return nil, fmt.Errorf("cannot execute %s", path)
			}
		}
	}
	isolateVersionCommand(cmd)
	// Own stdout separately so Wait reports the wrapper's exit even when a
	// descendant still holds the pipe. The drain has its own cleanup path.
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	cmd.Stdout = writer
	err = cmd.Start()
	_ = writer.Close()
	if err != nil {
		return nil, err
	}

	var output []byte
	var readErr error
	drained := make(chan struct{})
	go func() {
		output, readErr = io.ReadAll(reader)
		close(drained)
	}()
	waitErr := cmd.Wait()
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-drained:
		return output, errors.Join(waitErr, readErr)
	case <-timer.C:
		stopErr := cmd.Cancel()
		if errors.Is(stopErr, os.ErrProcessDone) {
			stopErr = nil
		}
		_ = reader.Close()
		<-drained
		return nil, errors.Join(waitErr, exec.ErrWaitDelay, stopErr)
	}
}

func readVersion(command []string, execute versionCommand) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), versionTimeout)
	defer cancel()
	output, err := execute(ctx, command)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(string(output), "\n")
	version := strings.TrimSpace(first)
	if version == "" {
		return "", errors.New("empty version output")
	}
	if strings.ContainsRune(version, '\t') {
		return "", errors.New("version contains a tab")
	}
	return version, nil
}

func loadHarnessVersionChecks(path string, rows []row) ([]harnessVersionCheck, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	classes := map[string]string{}
	for _, r := range rows {
		if previous := classes[r.Harness]; previous != "" && previous != r.Class {
			return nil, fmt.Errorf("harness %q has conflicting classes in live-tests.tsv", r.Harness)
		}
		classes[r.Harness] = r.Class
	}
	seen := map[string]bool{}
	var supported []harnessVersionCheck
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, raw, ok := strings.Cut(line, "\t")
		command := strings.Fields(raw)
		if !ok || name == "" || len(command) == 0 || strings.ContainsRune(raw, '\t') {
			return nil, fmt.Errorf("invalid live-harnesses.tsv entry for %q", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("harness %q appears twice in live-harnesses.tsv", name)
		}
		seen[name] = true
		class, listed := classes[name]
		// Antigravity's version command ships ahead of its first live test.
		if !listed && name != "antigravity" {
			return nil, fmt.Errorf("harness %q in live-harnesses.tsv is missing from live-tests.tsv", name)
		}
		if class != "candidate" {
			supported = append(supported, harnessVersionCheck{name, command})
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	for _, r := range rows {
		if !seen[r.Harness] {
			return nil, fmt.Errorf("harness %q in live-tests.tsv is missing from live-harnesses.tsv", r.Harness)
		}
	}
	return supported, nil
}

type versionRecord struct {
	harness, version, recordedAt string
}

func loadVersionState(path string) ([]versionRecord, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var records []versionRecord
	seen := map[string]bool{}
	scanner := bufio.NewScanner(file)
	for line := 1; scanner.Scan(); line++ {
		fields := strings.Split(scanner.Text(), "\t")
		if len(fields) != 3 || fields[0] == "" || fields[1] == "" {
			return nil, fmt.Errorf("invalid version state row %d", line)
		}
		if seen[fields[0]] {
			return nil, fmt.Errorf("duplicate version for %q", fields[0])
		}
		if _, err := time.Parse(time.RFC3339, fields[2]); err != nil {
			return nil, fmt.Errorf("invalid timestamp for %q: %w", fields[0], err)
		}
		seen[fields[0]] = true
		records = append(records, versionRecord{fields[0], fields[1], fields[2]})
	}
	return records, scanner.Err()
}

func writeVersionState(path string, records []versionRecord) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".live-versions-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writer := bufio.NewWriter(file)
	for _, record := range records {
		fmt.Fprintf(writer, "%s\t%s\t%s\n", record.harness, record.version, record.recordedAt)
	}
	writeErr := writer.Flush()
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func runChanged(out io.Writer, root, logDir string, rows []row, opts options, inherited []string, execute execFunc, version versionCommand) int {
	checks, err := loadHarnessVersionChecks(filepath.Join(root, "scripts", "live-harnesses.tsv"), rows)
	if err != nil {
		fmt.Fprintln(out, "live-test:", err)
		return 2
	}
	records, err := loadVersionState(opts.State)
	if err != nil {
		fmt.Fprintf(out, "live-test: read --state %s: %v\n", opts.State, err)
		return 2
	}
	positions := map[string]int{}
	for i, record := range records {
		positions[record.harness] = i
	}
	smokeCounts := map[string]int{}
	for _, r := range rows {
		if r.Tier == "smoke" && r.Status == "runnable" && !r.FaultInjection {
			smokeCounts[r.Harness]++
		}
	}
	var changed []versionRecord
	changedNames := map[string]bool{}
	code := 0
	for _, check := range checks {
		name := check.name
		current, err := readVersion(check.command, version)
		if errors.Is(err, exec.ErrNotFound) {
			fmt.Fprintf(out, "  %s  not installed\n", name)
			continue
		}
		if err != nil {
			fmt.Fprintf(out, "  %s  version unreadable: %s\n", name, err)
			code = 1
			continue
		}
		old := "none"
		if i, ok := positions[name]; ok {
			old = records[i].version
			if old == current {
				fmt.Fprintf(out, "  %s  %s unchanged\n", name, current)
				continue
			}
		}
		if count := smokeCounts[name]; count > 0 {
			fmt.Fprintf(out, "  %s  %s -> %s: running %d smoke rows\n", name, old, current, count)
		} else {
			fmt.Fprintf(out, "  %s  %s -> %s: no short check\n", name, old, current)
		}
		changed = append(changed, versionRecord{harness: name, version: current})
		changedNames[name] = true
	}
	var selected, excluded []row
	for _, r := range rows {
		if !changedNames[r.Harness] || r.Tier != "smoke" {
			continue
		}
		if r.Status != "runnable" {
			excluded = append(excluded, r)
		} else if !r.FaultInjection {
			selected = append(selected, r)
		}
	}
	printExcluded(out, excluded)
	var failed map[string]bool
	if len(selected) > 0 {
		var rowCode int
		failed, rowCode = runRows(out, root, logDir, selected, opts, inherited, execute)
		code = max(code, rowCode)
	} else if opts.DryRun {
		fmt.Fprintln(out, "Dry run: nothing executed.")
	}
	if code == 2 || opts.DryRun {
		return code
	}
	updated := false
	for _, record := range changed {
		if failed[record.harness] {
			continue
		}
		record.recordedAt = time.Now().UTC().Format(time.RFC3339)
		if i, ok := positions[record.harness]; ok {
			records[i] = record
		} else {
			records = append(records, record)
		}
		updated = true
	}
	if updated {
		if err := writeVersionState(opts.State, records); err != nil {
			fmt.Fprintf(out, "live-test: write --state %s: %v\n", opts.State, err)
			return 1
		}
	}
	return code
}
