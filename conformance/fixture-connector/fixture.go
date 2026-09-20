package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"
)

type fixture struct {
	client   *publicClient
	ledger   *effectLedger
	input    io.Reader
	output   *controlWriter
	mu       sync.Mutex
	subjects map[string]*fixtureSubject
}

var errTerminate = errors.New("fixture terminated")

func newFixture(teamup, project, stateDir string, input io.Reader, output io.Writer) (*fixture, error) {
	discovery, err := discoverRuntime(teamup, project)
	if err != nil {
		return nil, err
	}
	ledger, err := openEffectLedger(stateDir)
	if err != nil {
		return nil, err
	}
	return &fixture{client: newPublicClient(discovery), ledger: ledger, input: input,
		output: &controlWriter{writer: output}, subjects: make(map[string]*fixtureSubject)}, nil
}

func (fixture *fixture) run() error {
	err := readControlLines(fixture.input, fixture.handle)
	fixture.mu.Lock()
	for _, subject := range fixture.subjects {
		subject.stop(false)
	}
	fixture.mu.Unlock()
	if errors.Is(err, errTerminate) {
		return nil
	}
	return err
}

func (fixture *fixture) handle(command controlCommand) error {
	if command.Command == "terminate" {
		if err := fixture.respond(command, map[string]any{"terminated": true}); err != nil {
			return err
		}
		return errTerminate
	}
	fixture.mu.Lock()
	subject := fixture.subjects[command.Subject]
	fixture.mu.Unlock()
	var result any
	var err error
	switch command.Command {
	case "attach", "reconnect":
		result, err = fixture.attach(command, subject)
	case "publish_status":
		if subject == nil {
			err = errors.New("subject is not attached")
		} else {
			result, err = subject.publish(command.Methods)
		}
	case "pause":
		if subject == nil {
			err = errors.New("subject is not attached")
		} else {
			err = subject.pause(command.RequestID, command.Gate, command.DeliveryID)
			result = map[string]any{"gate": command.Gate, "delivery_id": command.DeliveryID}
		}
	case "release":
		if subject == nil {
			err = errors.New("subject is not attached")
		} else {
			err = subject.release(command.Gate, command.DeliveryID)
			result = map[string]any{"gate": command.Gate, "delivery_id": command.DeliveryID}
		}
	case "set_native":
		if subject == nil {
			err = errors.New("subject is not attached")
		} else {
			result, err = subject.setNative(command.Available, command.ActiveTurn, command.FinishMode)
		}
	case "race_start":
		if subject == nil {
			err = errors.New("subject is not attached")
		} else {
			result, err = subject.raceStart(command.DeliveryID)
		}
	case "send_message":
		if subject == nil {
			err = errors.New("subject is not attached")
		} else {
			result, err = subject.sendMessage(command.RequestID, command.ChannelID, command.RecipientMemberID, command.Text)
		}
	case "close":
		if subject == nil {
			err = errors.New("subject is not attached")
		} else {
			err = subject.stop(true)
			fixture.removeSubject(command.Subject, subject)
			result = map[string]any{"closed": err == nil}
		}
	case "crash":
		if subject == nil {
			err = errors.New("subject is not attached")
		} else {
			subject.stop(false) // deliberately omit DELETE /v1/session
			fixture.removeSubject(command.Subject, subject)
			result = map[string]any{"crashed": true}
		}
	case "ledger":
		result = map[string]any{"records": fixture.ledger.snapshot(command.Subject)}
	default:
		return fmt.Errorf("unknown control command %q", command.Command)
	}
	if err != nil {
		return fixture.respondError(command, "command_failed", err.Error())
	}
	return fixture.respond(command, result)
}

func (fixture *fixture) attach(command controlCommand, existing *fixtureSubject) (any, error) {
	if command.DisplayName == "" {
		return nil, errors.New("display_name is required")
	}
	if existing != nil {
		if command.Command != "reconnect" {
			return nil, errors.New("subject is already attached")
		}
		if err := existing.stop(true); err != nil {
			return nil, err
		}
		fixture.removeSubject(command.Subject, existing)
	}
	subject, err := attachSubject(context.Background(), fixture.client, fixture.ledger, fixture.output,
		command.Subject, command.DisplayName)
	if err != nil {
		return nil, err
	}
	fixture.mu.Lock()
	fixture.subjects[command.Subject] = subject
	fixture.mu.Unlock()
	return map[string]any{"member_id": subject.memberID, "channel_ids": subject.channelIDs,
		"instructions": subject.instructions}, nil
}

func (fixture *fixture) removeSubject(name string, subject *fixtureSubject) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.subjects[name] == subject {
		delete(fixture.subjects, name)
	}
}

func (fixture *fixture) respond(command controlCommand, result any) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	ok := true
	return fixture.output.write(controlEnvelope{Type: "response", RequestID: command.RequestID,
		Subject: command.Subject, OK: &ok, Result: data})
}

func (fixture *fixture) respondError(command controlCommand, code, message string) error {
	ok := false
	return fixture.output.write(controlEnvelope{Type: "response", RequestID: command.RequestID,
		Subject: command.Subject, OK: &ok, Error: &controlError{Code: code, Message: message}})
}

func canonicalMethods(values []string) ([]string, error) {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		switch value {
		case "queue", "steer", "definite-unavailable":
		default:
			return nil, fmt.Errorf("unknown fixture method %q", value)
		}
		if _, duplicate := seen[value]; duplicate {
			return nil, fmt.Errorf("duplicate fixture method %q", value)
		}
		seen[value] = struct{}{}
	}
	result := append([]string(nil), values...)
	sort.Strings(result)
	return result, nil
}

var exitProcess = os.Exit
