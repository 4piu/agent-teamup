package claudehistory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// Summary reads at most 1 MiB from the start, stopping when the first
// recorded cwd and user text have been found.
func Summary(ctx context.Context, path string) (title, folder string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	return summaryReader(ctx, f)
}

const summaryBytes = 1 << 20

func summaryReader(ctx context.Context, source io.Reader) (title, folder string, err error) {
	scan := bufio.NewReader(io.LimitReader(source, summaryBytes))
	foundFolder, foundUser := false, false
	for {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		line, e := scan.ReadBytes('\n')
		if e == io.EOF {
			break
		} // A partial line may still be being written.
		if e != nil {
			return "", "", e
		}
		var meta struct {
			CWD string `json:"cwd"`
		}
		if !foundFolder && json.Unmarshal(line, &meta) == nil && meta.CWD != "" {
			folder = meta.CWD
			foundFolder = true
		}
		if !foundUser {
			var r struct {
				Type        string
				IsSidechain bool `json:"isSidechain"`
				Message     struct{ Content json.RawMessage }
			}
			head := line
			if len(head) > 320 {
				head = head[:320]
			}
			if json.Unmarshal(line, &r) == nil && r.Type == "user" && !r.IsSidechain && !bytes.Contains(head, []byte(`"attachment":{`)) {
				var text string
				if json.Unmarshal(r.Message.Content, &text) != nil {
					var blocks []struct{ Type, Text string }
					_ = json.Unmarshal(r.Message.Content, &blocks)
					var parts []string
					for _, b := range blocks {
						if b.Type == "text" {
							parts = append(parts, b.Text)
						}
					}
					text = strings.Join(parts, "\n")
				}
				if text != "" {
					title = text
					foundUser = true
					if len(title) > 256 {
						title = title[:256]
						for !utf8.ValidString(title) {
							title = title[:len(title)-1]
						}
					}
				}
			}
		}

		if foundFolder && foundUser {
			break
		}
	}
	return title, folder, nil
}
