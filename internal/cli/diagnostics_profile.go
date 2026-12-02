package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/project"
)

const profileUsage = "teamup diagnostics profile KIND [--seconds N] [--out PATH] [--json]"

func runDiagnosticsProfile(args []string, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, err)
		return ExitFailure
	}
	if len(args) == 0 {
		return fail(errors.New("usage: " + profileUsage))
	}
	kind := args[0]
	flags := flag.NewFlagSet("diagnostics profile", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	secondsArg := flags.String("seconds", "", "CPU recording duration")
	out := flags.String("out", "", "profile output path")
	asJSON := flags.Bool("json", false, "write a JSON result")
	if err := flags.Parse(args[1:]); err != nil {
		return fail(err)
	}
	if flags.NArg() > 0 {
		return fail(fmt.Errorf("unexpected argument %q", flags.Arg(0)))
	}
	var secondsValue *string
	explicitOut := false
	flags.Visit(func(field *flag.Flag) {
		switch field.Name {
		case "seconds":
			secondsValue = secondsArg
		case "out":
			explicitOut = true
		}
	})
	if explicitOut && *out == "" {
		return fail(errors.New("out must be a nonempty path"))
	}
	seconds, err := httpapi.ProfileSeconds(kind, secondsValue)
	if err != nil {
		return fail(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	selected, err := project.Discover(ctx, ".")
	if err != nil {
		return fail(err)
	}
	client, handle, err := runningClient(ctx)
	if err != nil {
		return fail(err)
	}
	if client == nil {
		return fail(errors.New("The room server isn't running. Start it with `teamup server up -d`."))
	}
	defer client.close()
	defer client.closeSession(context.Background(), chatSession{Handle: handle})

	path := *out
	if !explicitOut {
		directory := filepath.Join(selected.Root, ".teamup", "logs", "profiles")
		if err := os.MkdirAll(directory, 0700); err != nil {
			return fail(err)
		}
		path = filepath.Join(directory, kind+"-"+time.Now().UTC().Format("20060102T150405Z")+".pb.gz")
	}
	if _, err := os.Lstat(path); err == nil {
		return fail(fmt.Errorf("%s already exists.", path))
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}

	file, err := os.CreateTemp(filepath.Dir(path), ".teamup-profile-*")
	if err != nil {
		return fail(err)
	}
	defer os.Remove(file.Name())
	defer file.Close()

	var duration *int
	if seconds > 0 {
		duration = &seconds
		progress := stdout
		if *asJSON {
			progress = stderr
		}
		if _, err := fmt.Fprintf(progress, "Recording CPU for %d s…\n", seconds); err != nil {
			return fail(err)
		}
	}
	count, err := client.readProfile(ctx, handle, kind, seconds, file)
	if err != nil {
		return fail(err)
	}
	if err := file.Close(); err != nil {
		return fail(err)
	}
	// Publish the complete profile atomically. A concurrent writer can win
	// the name between the early check and this link.
	if err := os.Link(file.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fail(fmt.Errorf("%s already exists.", path))
		}
		return fail(err)
	}
	if *asJSON {
		err = json.NewEncoder(stdout).Encode(struct {
			Kind    string `json:"kind"`
			Path    string `json:"path"`
			Bytes   int64  `json:"bytes"`
			Seconds *int   `json:"seconds"`
		}{Kind: kind, Path: path, Bytes: count, Seconds: duration})
	} else {
		_, err = fmt.Fprintf(stdout, "Saved %s profile to %s. Open it with: go tool pprof -http=localhost:0 %s\n", kind, path, path)
	}
	if err != nil {
		return fail(err)
	}
	return ExitOK
}

func (client *chatAPIClient) readProfile(ctx context.Context, handle, kind string, seconds int, output io.Writer) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second+chatRequestTimeout)
	defer cancel()
	path := "/v1/diagnostics/profiles/" + kind
	if seconds > 0 {
		path += "?seconds=" + strconv.Itoa(seconds)
	}
	response, err := client.openRequest(ctx, http.MethodGet, path, nil, handle, nil)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		data, err := io.ReadAll(io.LimitReader(response.Body, 25<<20))
		if err != nil {
			return 0, err
		}
		return 0, decodeCLIAPIError(response.StatusCode, data)
	}
	if response.Header.Get("Content-Type") != httpapi.ProfileContentType {
		return 0, errors.New("local API returned an invalid profile response")
	}
	return io.Copy(output, response.Body)
}
