package configprovider

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestWriteBuiltInRoomInstructionsRetriesAfterInterruptedWrite(t *testing.T) {
	const leftover = "instructions/.room.md.tmp-interrupted"
	for _, tc := range []struct {
		name, content string
	}{
		{"empty temp file", ""},
		{"partial temp file", "A message can reach"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newRoot(t)
			put(t, root, leftover, tc.content)
			if err := WriteBuiltInRoomInstructions(root); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{leftover: tc.content, roomInstrFile: BuiltInRoomInstructions}
			if got := snapshotDir(t, root); !reflect.DeepEqual(got, want) {
				t.Fatalf("instruction files after retry = %q, want %q", got, want)
			}
		})
	}
}

type instructionReaderFunc func([]byte) (int, error)

func (read instructionReaderFunc) Read(data []byte) (int, error) { return read(data) }

func TestWriteBuiltInRoomInstructionsPublishesOnlyCompleteText(t *testing.T) {
	root := newRoot(t)
	path := filepath.Join(root, filepath.FromSlash(roomInstrFile))
	const partial = "A message can reach"
	interrupted := errors.New("interrupted instructions write")
	text := io.MultiReader(strings.NewReader(partial), instructionReaderFunc(func([]byte) (int, error) {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("room.md was visible during a partial write: %v", err)
		}
		for _, contents := range snapshotDir(t, root) {
			if contents == partial {
				return 0, interrupted
			}
		}
		t.Error("partial instructions never reached disk")
		return 0, interrupted
	}))

	if err := writeBuiltInRoomInstructions(root, text); !errors.Is(err, interrupted) {
		t.Fatalf("first write = %v, want interruption", err)
	}
	if got := snapshotDir(t, root); len(got) != 0 {
		t.Fatalf("files left after interruption: %q", got)
	}
	if err := WriteBuiltInRoomInstructions(root); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != BuiltInRoomInstructions {
		t.Fatalf("room.md after retry = %q, %v", data, err)
	}
}
