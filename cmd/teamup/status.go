package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func writePlainStatus(stdout io.Writer) {
	defer fmt.Fprintln(stdout, "All commands: teamup help")
	cwd, err := os.Getwd()
	if err != nil {
		writeUnknownStatus(stdout, ".", err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	selected, err := project.Discover(ctx, cwd)
	if isNoProject(err) {
		fmt.Fprintln(stdout, "Teamup isn't set up in this folder.\n  teamup setup    Set it up and start the room")
		return
	}
	if err != nil {
		writeUnknownStatus(stdout, filepath.Base(cwd), err)
		return
	}

	folder := filepath.Base(selected.Root)
	status, state, err := runtimecore.InspectPassive(ctx, selected.Root)
	if err != nil {
		writeUnknownStatus(stdout, folder, err)
		return
	}
	if state == runtimecore.PassiveServerAbsent {
		fmt.Fprintf(stdout, "Teamup · %s · stopped\n  teamup start    Start the room\n", folder)
		return
	}
	total, online, needs, err := cli.RoomAgentCounts(ctx, status.SocketPath)
	if err != nil {
		writeUnknownStatus(stdout, folder, err)
		return
	}

	address := cli.SavedRoomAddress(selected.Root)
	if address == "" {
		address = "not open: run teamup open"
	}
	agents := "Agents   none yet"
	if total > 0 {
		agents = agentCountLine(online, needs)
	}
	fmt.Fprintf(stdout, "Teamup · %s · running\n  Room     %s\n  %s\n", folder, address, agents)
	fmt.Fprint(stdout, `
Common
  teamup open         Open the room in your browser
  teamup inbox        Read your new messages
  teamup send         Send a message
  teamup agent list   See what each agent is doing

`)
}

func writeUnknownStatus(stdout io.Writer, folder string, err error) {
	fmt.Fprintf(stdout, "Teamup · %s · can't tell if the room is running (%s)\n", folder, strings.Join(strings.Fields(err.Error()), " "))
}
