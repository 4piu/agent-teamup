package configprovider

import (
	"reflect"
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
