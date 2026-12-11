package webserver

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestConsumeStopRetriesClaimAfterCleanupFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires a directory whose write permission can be removed with chmod")
	}
	for _, test := range []struct {
		name         string
		publishStale bool
	}{
		{name: "claim only"},
		{name: "new stale request", publishStale: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := privateStopTestDirectory(t)
			t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })
			current := Generation{PID: os.Getpid(), StartedAt: time.Now().UTC()}
			if err := RequestStop(directory, current); err != nil {
				t.Fatal(err)
			}
			stop, err := consumeStop(directory, current, func(path string) (stopRequest, bool, error) {
				request, valid, err := readStopRequest(path)
				if err != nil || !valid || !request.Equal(current) {
					t.Fatal("did not read the current request")
				}
				if err := os.Chmod(directory, 0o500); err != nil {
					t.Fatal(err)
				}
				return request, valid, nil
			})
			if stop || !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("cleanup failure = %v, %v", stop, err)
			}
			if err := os.Chmod(directory, 0o700); err != nil {
				t.Fatal(err)
			}
			if test.publishStale {
				stale := Generation{PID: current.PID, StartedAt: current.StartedAt.Add(-time.Minute)}
				if err := RequestStop(directory, stale); err != nil {
					t.Fatal(err)
				}
			}
			if stop, err := ConsumeStop(directory, current); !stop || err != nil {
				t.Fatalf("retry did not act on the current claim: %v, %v", stop, err)
			}
			if stop, err := ConsumeStop(directory, current); stop || err != nil {
				t.Fatalf("a consumed claim stopped the server again: %v, %v", stop, err)
			}
		})
	}
}

func TestConsumeStopRetriesClaimAfterReadFailure(t *testing.T) {
	directory := privateStopTestDirectory(t)
	current := Generation{PID: os.Getpid(), StartedAt: time.Now().UTC()}
	if err := RequestStop(directory, current); err != nil {
		t.Fatal(err)
	}
	stop, err := consumeStop(directory, current, func(string) (stopRequest, bool, error) {
		return stopRequest{}, false, fs.ErrPermission
	})
	if stop || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("read failure = %v, %v", stop, err)
	}
	if stop, err := ConsumeStop(directory, current); !stop || err != nil {
		t.Fatalf("retry did not act on the current claim: %v, %v", stop, err)
	}
}

func TestConsumeStopDiscardsInvalidDocument(t *testing.T) {
	directory := privateStopTestDirectory(t)
	current := Generation{PID: os.Getpid(), StartedAt: time.Now().UTC()}
	if err := os.WriteFile(filepath.Join(directory, stopRequestFile), []byte(`{"format_version":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if stop, err := ConsumeStop(directory, current); stop || err != nil {
		t.Fatalf("invalid document = %v, %v", stop, err)
	}
	if err := RequestStop(directory, current); err != nil {
		t.Fatal(err)
	}
	if stop, err := ConsumeStop(directory, current); !stop || err != nil {
		t.Fatalf("invalid document blocked the current request: %v, %v", stop, err)
	}
}

func TestConsumeStopKeepsRequestPublishedWhileReading(t *testing.T) {
	directory := privateStopTestDirectory(t)
	current := Generation{PID: os.Getpid(), StartedAt: time.Now().UTC()}
	stale := Generation{PID: current.PID, StartedAt: current.StartedAt.Add(-time.Minute)}
	if err := RequestStop(directory, stale); err != nil {
		t.Fatal(err)
	}
	stop, err := consumeStop(directory, current, func(path string) (stopRequest, bool, error) {
		request, valid, err := readStopRequest(path)
		if err != nil || !valid || !request.Equal(stale) {
			t.Fatal("did not read the stale request")
		}
		if err := RequestStop(directory, current); err != nil {
			t.Fatal(err)
		}
		return request, valid, nil
	})
	if stop || err != nil {
		t.Fatalf("stale request stopped the server: %v, %v", stop, err)
	}
	if stop, err := ConsumeStop(directory, current); !stop || err != nil {
		t.Fatalf("current request did not survive: %v, %v", stop, err)
	}
	if stop, err := ConsumeStop(directory, current); stop || err != nil {
		t.Fatalf("current request was not consumed: %v, %v", stop, err)
	}
}

func TestConsumeStopDiscardsInvalidFileBeforeCurrentRequest(t *testing.T) {
	for _, test := range []struct {
		name          string
		mode          os.FileMode
		withDirectory bool
	}{
		{name: "public file", mode: 0o644},
		{name: "unreadable file", mode: 0o000},
		{name: "directory with contents", withDirectory: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := privateStopTestDirectory(t)
			current := Generation{PID: os.Getpid(), StartedAt: time.Now().UTC()}
			path := filepath.Join(directory, stopRequestFile)
			if test.withDirectory {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "keep"), []byte("preserve me"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				if runtime.GOOS == "windows" {
					t.Skip("Unix file modes")
				}
				if err := RequestStop(directory, current); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, test.mode); err != nil {
					t.Fatal(err)
				}
			}
			stop, err := ConsumeStop(directory, current)
			if stop {
				t.Error("invalid file stopped the server")
			}
			if err != nil {
				t.Errorf("invalid file returned an error: %v", err)
			}
			if err := RequestStop(directory, current); err != nil {
				t.Fatal(err)
			}
			if stop, err := ConsumeStop(directory, current); !stop || err != nil {
				t.Fatalf("invalid file blocked the current request: %v, %v", stop, err)
			}
			if test.withDirectory {
				paths, err := filepath.Glob(filepath.Join(directory, "*", "*", "keep"))
				if err != nil || len(paths) != 1 {
					t.Fatalf("discarded directory contents = %v, %v", paths, err)
				}
				if data, err := os.ReadFile(paths[0]); string(data) != "preserve me" || err != nil {
					t.Fatalf("discarded directory contents = %q, %v", data, err)
				}
			}
		})
	}
}
