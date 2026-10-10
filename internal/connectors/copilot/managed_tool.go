package copilot

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// RunManagedHold keeps the exact managed Copilot member present, executes
// bounded tool calls, and relays terminal ACP-prompt deliveries over one
// private multiplexed stdio stream.
func RunManagedHold(ctx context.Context, input io.Reader, output io.Writer, sessionID string) error {
	return RunManagedHoldProfile(ctx, input, output, sessionID, managedBootstrapProfile(), PromptMethodID)
}

func managedBootstrapProfile() connectorchat.Profile {
	return connectorchat.Profile{
		AdapterID: "copilot-acp", AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Copilot", Description: "GitHub Copilot CLI managed ACP conversation",
	}
}

// RunManagedHoldProfile provides harness-neutral managed ACP presence and
// prompt delivery. The entrypoint supplies immutable identity metadata and one
// exact method; neither is accepted from the model or private stream.
func RunManagedHoldProfile(ctx context.Context, input io.Reader, output io.Writer, sessionID string, profile connectorchat.Profile, promptMethodID string) error {
	return RunManagedHoldMethods(ctx, input, output, sessionID, profile, []ManagedMethod{{
		MethodID: promptMethodID, DisplayLabel: "Execute ACP prompt",
		SuccessBoundary: profile.DisplayPrefix + " returned a terminal result for the exact ACP prompt.",
		ResponseKind:    "terminal_prompt", NativeAction: "start",
	}})
}

// ManagedMethod defines one fixed native delivery contract for a managed
// connector. It is supplied by trusted connector code, never by the private
// stream or model.
type ManagedMethod struct {
	MethodID, DisplayLabel, SuccessBoundary string
	ResponseKind                            string
	NativeAction                            string
}

// RunManagedHoldMethods is the multi-method form used by native harnesses such
// as Pi that distinguish queued follow-up from queued steering.
func RunManagedHoldMethods(ctx context.Context, input io.Reader, output io.Writer, sessionID string, profile connectorchat.Profile, methods []ManagedMethod) error {
	return RunManagedHoldSubject(ctx, input, output, sessionID, profile, methods, func(value string) bool {
		canonical, err := canonicalSessionID(value)
		return err == nil && canonical == value
	})
}

// RunManagedHoldSubject is the native-subject form used by structured
// harnesses whose stable root identity is not a UUID. The validator is trusted
// connector code and runs before Teamup attachment or output.
func RunManagedHoldSubject(ctx context.Context, input io.Reader, output io.Writer, subject string, profile connectorchat.Profile, methods []ManagedMethod, validSubject func(string) bool) error {
	return runManagedHoldSubject(ctx, input, output, subject, profile, methods, validSubject, "", false)
}

// RunPinnedHoldSubject gives a BYOC plugin the same persistent hold protocol
// while checking its installed room intent on initial attach and reconnect.
// Its native delivery receipt is proven, so a joined BYOC thread gets push.
func RunPinnedHoldSubject(ctx context.Context, input io.Reader, output io.Writer, subject string, profile connectorchat.Profile, methods []ManagedMethod, validSubject func(string) bool, expectedRoomID string) error {
	return runManagedHoldSubject(ctx, input, output, subject, profile, methods, validSubject, expectedRoomID, true)
}

// byocPush enables native delivery for a user-started (BYOC) conversation;
// it is false where the harness's native acceptance boundary is unproven.
func runManagedHoldSubject(ctx context.Context, input io.Reader, output io.Writer, subject string, profile connectorchat.Profile, methods []ManagedMethod, validSubject func(string) bool, expectedRoomID string, byocPush bool) error {
	if validSubject == nil || !validSubject(subject) {
		return errors.New("managed native subject or session ID is invalid")
	}
	if profile.AdapterID == "" || profile.AdapterVersion == "" || profile.SubjectNamespace == "" || profile.DisplayPrefix == "" || profile.Description == "" {
		return errors.New("managed ACP profile is incomplete")
	}
	support, methodIndex, err := managedNativeMethods(methods)
	if err != nil {
		return err
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	managedContext, err := connectorchat.ManagedContextFromEnvironment(profile.SubjectNamespace, subject)
	if err != nil {
		return err
	}
	if managedContext == nil {
		return runBYOCHoldSubject(runCtx, input, output, subject, profile, support, methodIndex, expectedRoomID, byocPush)
	}
	room, err := localroom.New(runCtx, localroom.Options{
		ManagedContext: managedContext,
		// A managed worker's startup attachment is not a use.
		PassiveStartup: true,
		Profile:        profile,
		ExpectedRoomID: expectedRoomID,
		Subject:        subject, NativeSupport: support,
		InitialStatus: localroom.AgentStatus{Status: "unknown"},
	})
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = room.Close(closeCtx)
	}()
	attachment := room.AcknowledgeInitialInstructions()
	if attachment.MemberID == "" || attachment.NativeSubject != subject {
		return errors.New("managed ACP presence attached to the wrong member")
	}
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	stream := &managedStream{pending: make(map[uint64]chan managedFrame)}
	stream.encode = func(frame managedFrame) error { return encoder.Encode(frame) }
	if err = stream.write(managedFrame{Kind: "ready", MemberID: attachment.MemberID, NativeSubject: attachment.NativeSubject}); err != nil {
		return err
	}
	store, ok := any(room).(managedDeliveryStore)
	if !ok {
		return errors.New("managed Copilot room does not implement delivery storage")
	}
	pump := &managedDeliveryPump{room: room, store: store, stream: stream, methods: methodIndex, displayName: profile.DisplayPrefix}
	deliveriesStarted := false
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 32<<10), connectorchat.MaximumToolInputBytes+(64<<10))
	for scanner.Scan() {
		var frame managedFrame
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			return errors.New("invalid managed Copilot tool request")
		}
		switch frame.Kind {
		case "delivery_enable":
			if frame.ID != 0 || deliveriesStarted {
				return errors.New("invalid managed Copilot delivery enablement")
			}
			deliveriesStarted = true
			go pump.run(runCtx)
		case "native_status":
			if err := pump.observeStatus(runCtx, frame); err != nil {
				return err
			}
		case "tool_request":
			if frame.ID == 0 || len(frame.Input) == 0 {
				return errors.New("invalid managed Copilot tool request")
			}
			result, callErr := connectorchat.ExecuteTool(runCtx, room, frame.Method, frame.Input)
			reply := managedFrame{Kind: "tool_response", ID: frame.ID}
			if callErr != nil {
				reply.Error = strings.TrimSpace(callErr.Error())
				if reply.Error == "" || len(reply.Error) > 512 {
					reply.Error = "Teamup connector tool failed"
				}
			} else if reply.Result, err = json.Marshal(result); err != nil {
				return err
			}
			if err = stream.write(reply); err != nil {
				return err
			}
		case "delivery_response":
			if frame.ID == 0 || (frame.Outcome != "succeeded" && frame.Outcome != "failed" && frame.Outcome != "outcome_unknown") || !stream.resolve(frame) {
				return errors.New("invalid managed Copilot delivery response")
			}
		default:
			return errors.New("invalid managed Copilot stream frame")
		}
	}
	if err = scanner.Err(); err != nil {
		return err
	}
	return io.EOF
}
