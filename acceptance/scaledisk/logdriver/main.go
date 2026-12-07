// Command logdriver is the SCALEDISK tester's connector stand-in: it drives
// the real connector log writer (localroom.Room.LogDiagnostic) and nothing
// else. attached mode joins the running room as an agent member through
// localroom.New, so the writer sees a member ID; unattached mode uses the
// zero Room, which has no member (the "before its first attach" writer).
// Every line carries its label and a sequence number: "<label> <seq> <pad>".
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func main() {
	project := flag.String("project", "", "project root")
	mode := flag.String("mode", "attached", "attached | unattached")
	label := flag.String("label", "w", "writer label")
	subject := flag.String("subject", "", "native subject (attached)")
	total := flag.Int64("bytes", 0, "stop after writing this many payload bytes (0: use -lines)")
	lines := flag.Int("lines", 0, "stop after this many lines")
	lineBytes := flag.Int("line", 1024, "size of the text of each line")
	start := flag.Int("start", 1, "first sequence number")
	pause := flag.Duration("pause", 0, "pause between lines")
	stay := flag.Duration("stay", 0, "stay alive this long after the last line")
	at := flag.Int64("at", 0, "start writing at this Unix time in milliseconds (so processes overlap)")
	flag.Parse()
	if *project == "" {
		fmt.Fprintln(os.Stderr, "logdriver: -project is required")
		os.Exit(2)
	}
	if err := os.Chdir(*project); err != nil {
		fmt.Fprintln(os.Stderr, "logdriver:", err)
		os.Exit(2)
	}
	var room *localroom.Room
	if *mode == "attached" {
		var err error
		room, err = localroom.New(context.Background(), localroom.Options{
			ProjectRoot: *project,
			Profile: connectorchat.Profile{AdapterID: "scripted-log-writer", AdapterVersion: "1",
				SubjectNamespace: "fixture", DisplayPrefix: "SD", Description: "SCALEDISK log driver"},
			Subject:       *subject,
			InitialStatus: localroom.AgentStatus{Status: "unknown"},
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "logdriver: attach:", err)
			os.Exit(3)
		}
		fmt.Printf("MEMBER %s\n", room.Attachment().MemberID)
	} else {
		room = &localroom.Room{}
		fmt.Println("MEMBER none")
	}
	if *at > 0 {
		time.Sleep(time.Until(time.UnixMilli(*at)))
	}
	var written int64
	seq := *start
	for n := 0; ; n++ {
		if *lines > 0 && n >= *lines {
			break
		}
		if *total > 0 && written >= *total {
			break
		}
		head := fmt.Sprintf("%s %08d ", *label, seq)
		text := head + strings.Repeat("x", max(0, *lineBytes-len(head)))
		room.LogDiagnostic(text)
		written += int64(len(text)) + 1
		seq++
		if *pause > 0 {
			time.Sleep(*pause)
		}
	}
	fmt.Printf("DONE %d %d\n", seq-1, written)
	time.Sleep(*stay)
}
