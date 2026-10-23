package hold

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
	"github.com/google/uuid"
)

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
		canonical, err := canonicalUUID(value)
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
// A joined BYOC thread is woken through the plugin's native wake route.
func RunPinnedHoldSubject(ctx context.Context, input io.Reader, output io.Writer, subject string, profile connectorchat.Profile, methods []ManagedMethod, validSubject func(string) bool, expectedRoomID string) error {
	return runManagedHoldSubject(ctx, input, output, subject, profile, methods, validSubject, expectedRoomID, true)
}

// byocPush enables native wake-ups for a user-started (BYOC) conversation;
// it is false for a pull-only plugin with no native wake route.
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
	// Identity only: the initial instructions stay pending for the first
	// result's size-gated presentation.
	attachment := room.Attachment()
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
	pump := newManagedWakePump(room, stream, methodIndex, profile.DisplayPrefix, "")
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
			result, callErr := executeManagedTool(runCtx, room, frame.ID, frame.Method, frame.Input, frame.ResultEnvelope)
			reply := managedFrame{Kind: "tool_response", ID: frame.ID, Result: result}
			if callErr != nil {
				reply.Result = nil
				reply.Error = strings.TrimSpace(callErr.Error())
				if reply.Error == "" || len(reply.Error) > 512 {
					reply.Error = "Teamup connector tool failed"
				}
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

// executeManagedTool runs one managed tool call and presents its result as
// text, with pending instruction changes where they fit. A result stops
// presenting exactly the instructions it showed.
func executeManagedTool(ctx context.Context, room *localroom.Room, id uint64, method string, raw []byte, envelope *resultEnvelope) (json.RawMessage, error) {
	if connectorchat.RoomAdminTool(method) {
		if _, err := connectorchat.EncodeRoomAdmin(method, raw); err != nil {
			return nil, err
		}
	}
	size, err := resultSizer(id, envelope)
	if err != nil {
		return nil, err
	}
	var result holdResult
	if connectorchat.RenderedToolMethod(method) {
		result, err = executeMailboxTool(ctx, room, size, method, raw)
	} else {
		var presentation connectorchat.MailboxPresentation
		if presentation, err = basePresentation(ctx, size); err != nil {
			return nil, err
		}
		ctx, presentation.ResolveSettings = connectorchat.BindOperationSettings(ctx, room)
		var value map[string]any
		if method == "status" {
			value, err = statusResult(ctx, room, raw)
		} else if connectorchat.RoomAdminTool(method) {
			value, err = connectorchat.ExecuteRoomAdmin(ctx, room, method, raw)
		} else {
			value, err = connectorchat.ExecuteTool(ctx, pendingKeptRoom{room}, method, raw)
		}
		if err == nil {
			result, err = receiptResult(value, presentation)
		}
	}
	if err != nil {
		return nil, err
	}
	result, err = result.withRoomPolicy(room.PendingRoomInstructions())
	if err != nil {
		return nil, err
	}
	if !result.rendered.RoomPolicyRead {
		if result.rendered, err = connectorchat.DecorateBuildNotice(result.rendered, room, result.presentation); err != nil {
			return nil, err
		}
	}
	encoded, shown, err := result.decorate(room.PendingInstructionUpdates())
	if err == nil && len(shown) > 0 {
		room.ConsumePresentedInstructions(shown)
	}
	if err == nil {
		room.ConsumePresentedRoomInstructions(result.rendered.PresentedRoomInstructions)
		connectorchat.ConsumePresentedBuildNotice(room, result.rendered.PresentedBuildNotice)
		connectorchat.ReportMailboxSeen(ctx, room, result.rendered)
	}
	return encoded, err
}

// pendingKeptRoom leaves instruction state untouched for the size-gated
// decoration: nothing it forwards drains or acknowledges instructions.
type pendingKeptRoom struct{ connectorchat.ToolRoom }

func (pendingKeptRoom) TakeInstructionUpdates() []connectorchat.Instruction { return nil }

func (room pendingKeptRoom) AcknowledgeInitialInstructions() connectorchat.Attachment {
	return room.ToolRoom.Attachment()
}

// canonicalUUID returns the canonical text form of a UUID session ID.
func canonicalUUID(value string) (string, error) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return "", err
	}
	return parsed.String(), nil
}
