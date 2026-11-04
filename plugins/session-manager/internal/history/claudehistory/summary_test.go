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
		{"user beyond cap", "{\"cwd\":\"/first\"}\n" + strings.Repeat(" \n", 131072) + "{\"type\":\"user\",\"message\":{\"content\":\"late\"}}\n", "", "/first"},
		{"cwd beyond cap", strings.Repeat(" \n", 131072) + "{\"cwd\":\"/late\"}\n", "", ""},
		{"missing fields", "{}\n", "", ""},
		{"long line", strings.Repeat("x", 300000) + "\n{\"cwd\":\"/late\"}\n", "", ""},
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
		{"bounded", strings.Repeat(" \n", 1<<20), 256 << 10},
		{"oversized record", strings.Repeat("x", 1<<20), 256 << 10},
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
