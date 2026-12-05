package processfacts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDarwinProcessFactsReadTestProcess(t *testing.T) {
	reader := DarwinReader{}
	rows, _, epoch, ticks, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, err := CanonicalExecutable(executable)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.pid != os.Getpid() {
			continue
		}
		if row.exe != want || !strings.Contains(row.argv, filepath.Base(os.Args[0])) || row.ppid != os.Getppid() {
			t.Fatalf("unexpected test process facts: %+v, want executable %q", row, want)
		}
		started := epoch.Add(time.Duration(row.start/ticks) * time.Second)
		if started.Before(time.Now().Add(-time.Minute)) || started.After(time.Now()) {
			t.Fatalf("test process start time: %s", started)
		}
		all, err := (Scanner{Reader: reader}).Scan([]Target{{BindingID: "test"}})
		if err != nil || all["test"].OS != "darwin" {
			t.Fatalf("snapshot: %+v (%v)", all["test"], err)
		}
		return
	}
	t.Fatal("test process is absent from the kernel snapshot")
}
