package coreinstall

import (
	"bytes"
	"encoding/binary"
	"os"
	"reflect"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDarwinConnectorProcessReadsNativeArgv(t *testing.T) {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range processes {
		if int(entry.Proc.P_pid) == os.Getpid() {
			raw, err := unix.SysctlRaw("kern.procargs2", os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			args, err := darwinProcessArgs(raw)
			if err != nil || !reflect.DeepEqual(args, os.Args) {
				t.Fatalf("native argv = %q, %v, want %q", args, err, os.Args)
			}
			if _, err := staleExternalConnectors("", os.Args[0], time.Now()); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("current pid %d absent from process table", os.Getpid())
}

func TestDarwinProcessArgsIgnoresEnvironmentAndPreservesEmptyArgs(t *testing.T) {
	data := binary.NativeEndian.AppendUint32(nil, 4)
	data = append(data, []byte("/core\x00\x00/core\x00connector\x00\x00mcp\x00SECRET=value\x00")...)
	got, err := darwinProcessArgs(data)
	want := []string{"/core", "connector", "", "mcp"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, %v, want %q", got, err, want)
	}
	truncated := bytes.TrimSuffix(data, []byte("mcp\x00SECRET=value\x00"))
	if _, err := darwinProcessArgs(truncated); err == nil {
		t.Fatal("truncated argv accepted")
	}
}
