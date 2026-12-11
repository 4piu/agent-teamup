package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestNoArgTerminalRequiresBothFileDescriptors(t *testing.T) {
	inR, inW, _ := os.Pipe()
	defer inR.Close()
	defer inW.Close()
	outR, outW, _ := os.Pipe()
	defer outR.Close()
	defer outW.Close()
	if noArgTerminal(inR, outW) {
		t.Fatal("pipes were treated as a terminal")
	}
}

func TestNoArgumentNonTTYReportsUnboundFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	os.Stdout = w
	err = run(nil)
	_ = w.Close()
	os.Stdout = old
	const want = "Teamup isn't set up in this folder.\n  teamup setup    Set it up and start the room\nAll commands: teamup help\n"
	got, readErr := io.ReadAll(r)
	if err != nil || readErr != nil || string(got) != want {
		t.Fatalf("err=%v read=%v output=%q", err, readErr, got)
	}
}

func TestNoArgumentPTYLaunchesTUI(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "teamup")
	build := exec.Command("go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	// Keep the project's state isolated from the source checkout.
	runNoArgumentPTY(t, binary, t.TempDir())
}
