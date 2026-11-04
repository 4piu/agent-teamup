package claudehistory

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"unicode/utf8"
)

// Summary reads at most 256 KiB from the start, stopping when the first
// recorded cwd and user text have been found.
func Summary(ctx context.Context, path string) (title, folder string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	return summaryReader(ctx, f)
}

const summaryBytes = 256 << 10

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
		if r, valid := parseLine(line, 0); !foundUser && valid && r != nil && r.Type == "user" {
			if text := userText(r); text != "" {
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
		if foundFolder && foundUser {
			break
		}
	}
	return title, folder, nil
}
