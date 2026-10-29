package claudehistory

import (
	"context"
	"encoding/json"
	"os"
	"unicode/utf8"
)

// Summary reuses the transcript decoder and backward reader. It keeps only
// the earliest user's text and recorded cwd, rather than retaining history.
func Summary(ctx context.Context, path string) (title, folder string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", "", err
	}
	scan := newScanner(f, info.Size(), false)
	for {
		line, offset, ok, e := scan.next(ctx)
		if e != nil {
			return "", "", e
		}
		if !ok {
			break
		}
		var meta struct {
			CWD string `json:"cwd"`
		}
		if json.Unmarshal(line, &meta) == nil && meta.CWD != "" {
			folder = meta.CWD
		}
		if r, valid := parseLine(line, offset); valid && r != nil && r.Type == "user" {
			if text := userText(r); text != "" {
				title = text
				if len(title) > 256 {
					title = title[:256]
					for !utf8.ValidString(title) {
						title = title[:len(title)-1]
					}
				}
			}
		}
	}
	return title, folder, nil
}
