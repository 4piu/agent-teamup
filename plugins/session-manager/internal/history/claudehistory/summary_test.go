package claudehistory

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSummaryForwardBound(t *testing.T) {
	for _, tc := range []struct{ name, body, title, folder string }{
		{"first cwd", "{\"cwd\":\"/first\"}\n{\"cwd\":\"/later\"}\n", "", "/first"},
		{"user beyond cap", "{\"cwd\":\"/first\"}\n" + strings.Repeat(" \n", 524288) + "{\"type\":\"user\",\"message\":{\"content\":\"late\"}}\n", "", "/first"},
		{"cwd beyond cap", strings.Repeat(" \n", 524288) + "{\"cwd\":\"/late\"}\n", "", ""},
		{"missing fields", "{}\n", "", ""},
		{"long line", strings.Repeat("x", 1100000) + "\n{\"cwd\":\"/late\"}\n", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "t.jsonl")
			if e := os.WriteFile(p, []byte(tc.body), 0600); e != nil {
				t.Fatal(e)
			}
			title, folder, e := Summary(context.Background(), p)
			if e != nil || title != tc.title || folder != tc.folder {
				t.Fatalf("got %q %q %v; want %q %q", title, folder, e, tc.title, tc.folder)
			}
		})
	}
}

// The reader permits at most 1 MiB from the start, including record delimiters.
func TestSummaryOneMiBBoundary(t *testing.T) {
	const limit = 1 << 20
	const record = `{"cwd":"/project","type":"user","message":{"content":"hello"}}` + "\n"
	for _, tc := range []struct {
		name                  string
		end                   int
		wantTitle, wantFolder string
	}{
		{"just inside", limit - 1, "hello", "/project"},
		{"at bound", limit, "hello", "/project"},
		{"just outside", limit + 1, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Empty JSONL lines pad the first user/cwd record to the
			// specified byte offset without introducing either field.
			body := strings.Repeat("\n", tc.end-len(record)) + record
			r := &countedSummaryReader{r: strings.NewReader(body)}
			title, folder, err := summaryReader(context.Background(), r)
			if err != nil || title != tc.wantTitle || folder != tc.wantFolder {
				t.Fatalf("got %q %q %v; want %q %q", title, folder, err, tc.wantTitle, tc.wantFolder)
			}
			if want := min(len(body), limit); r.bytes != want {
				t.Fatalf("read %d bytes; want %d", r.bytes, want)
			}
		})
	}
}

type countedSummaryReader struct {
	r     io.Reader
	bytes int
}

func (r *countedSummaryReader) Read(p []byte) (int, error) {
	n, e := r.r.Read(p)
	r.bytes += n
	return n, e
}
func TestSummaryReadCostAndEarlyStop(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		max        int
	}{
		{"early", "{\"cwd\":\"/project\",\"type\":\"user\",\"message\":{\"content\":\"hello\"}}\n" + strings.Repeat("x", 2<<20), 4096},
		{"bounded", strings.Repeat(" \n", 1<<20), 1 << 20},
		{"oversized record", strings.Repeat("x", 1<<20), 1 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &countedSummaryReader{r: strings.NewReader(tc.body)}
			_, _, e := summaryReader(context.Background(), r)
			if e != nil || r.bytes > tc.max {
				t.Fatalf("bytes=%d max=%d error=%v", r.bytes, tc.max, e)
			}
		})
	}
}
