package manager

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
)

// maximumCandidateTitleRunes bounds a row title made from a preview. The
// Web UI truncates further to its own width.
const maximumCandidateTitleRunes = 200

type enrollCandidate struct {
	NativeConversationID string  `json:"native_conversation_id"`
	Title                string  `json:"title"`
	UpdatedAt            string  `json:"updated_at"`
	State                string  `json:"state"`
	MemberID             *string `json:"member_id"`
}

type enrollCandidatesResult struct {
	HarnessID     string            `json:"harness_id"`
	ObservedAt    string            `json:"observed_at"`
	Conversations []enrollCandidate `json:"conversations"`
	NextCursor    *string           `json:"next_cursor"`
}

// candidateRow is one native row that exact enroll would accept.
type candidateRow struct {
	id, title string
	updatedAt time.Time
}

type candidatePage struct {
	app, adapterID, subjectNamespace string
	rows                             []candidateRow
	next                             *string
}

// EnrollCandidates lists one native page of this project's conversations
// that worker.enroll could adopt, with each row's state from the store. It
// starts no turn and creates, archives or deletes nothing. Rows keep the
// app's order; the cursor goes back to the caller for the next page.
func (manager *NativeManager) EnrollCandidates(ctx context.Context, request EnrollCandidatesRequest) service.Outcome {
	input := request.Input
	var page candidatePage
	var refused service.Outcome
	switch input.HarnessID {
	case "codex":
		page, refused = manager.codexCandidates(ctx, input.Cursor)
	case "opencode":
		page, refused = manager.openCodeCandidates(ctx, input.Cursor)
	case "copilot":
		page, refused = manager.copilotCandidates(ctx, input.Cursor)
	default:
		return failure("unsupported_operation", "listing existing conversations is not supported for this app yet; adopt one by its exact conversation ID")
	}
	if refused.Terminal != "" {
		return refused
	}
	if page.next != nil {
		if *page.next == "" {
			return failure("provider_unavailable", page.app+" returned an empty page cursor")
		}
		if input.Cursor != nil && *page.next == *input.Cursor {
			return failure("provider_unavailable", page.app+" returned the same page cursor again, so the list would never end")
		}
		if !operations.EnrollCandidatesInputFits(input.HarnessID, *page.next) {
			return failure("provider_unavailable", page.app+" returned a page cursor too large to send back")
		}
	}
	locators := make([]string, 0, len(page.rows))
	seen := make(map[string]bool, len(page.rows))
	for _, row := range page.rows {
		if seen[row.id] {
			return failure("provider_unavailable", page.app+" listed the same conversation twice on one page")
		}
		seen[row.id] = true
		locators = append(locators, row.id)
	}
	states, err := manager.store.EnrollmentCandidateStates(ctx, page.adapterID, page.subjectNamespace, locators)
	if err != nil {
		return failure("internal_error", "the managed workers could not be read")
	}
	result := enrollCandidatesResult{HarnessID: input.HarnessID, Conversations: make([]enrollCandidate, 0, len(page.rows)), NextCursor: page.next}
	for _, row := range page.rows {
		candidate := enrollCandidate{NativeConversationID: row.id, Title: row.title, UpdatedAt: row.updatedAt.UTC().Format(time.RFC3339), State: "adoptable"}
		if state, found := states[row.id]; found {
			candidate.State = state.State
			candidate.MemberID = textPointer(state.MemberID)
		}
		result.Conversations = append(result.Conversations, candidate)
	}
	result.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > maximumConfigurationResult {
		return failure("provider_unavailable", page.app+" returned a conversation page that exceeds the supported result bound")
	}
	return service.Outcome{Terminal: "succeeded", Result: result}
}

func (manager *NativeManager) codexCandidates(ctx context.Context, cursor *string) (candidatePage, service.Outcome) {
	page := candidatePage{app: "Codex", adapterID: codex.AdapterID, subjectNamespace: codex.SubjectNamespace}
	profile, setup := manager.codexProbeProfile()
	if setup != "" {
		return page, failure("setup_required", setup)
	}
	probeCtx, cancel := boundedContext(ctx, controllerStartupTimeout)
	defer cancel()
	controller, finish, err := launchCatalogProbe(probeCtx, manager, profile, manager.runtime.LaunchProbe)
	defer finish()
	if err != nil {
		return page, failure("provider_unavailable", "the Codex App Server could not be started")
	}
	native, err := controller.ListThreads(probeCtx, profile.Workspace, cursor)
	if err != nil {
		return page, failure("provider_unavailable", "Codex did not return a readable conversation list")
	}
	page.next = native.NextCursor
	for _, thread := range native.Threads {
		if !thread.AdoptableRoot(profile.Workspace) {
			continue
		}
		title := candidateTitle(thread.Name)
		if title == "" {
			title = candidateTitle(thread.Preview)
		}
		page.rows = append(page.rows, candidateRow{id: thread.ID, title: title, updatedAt: thread.UpdatedAt})
	}
	return page, service.Outcome{}
}

func (manager *NativeManager) openCodeCandidates(ctx context.Context, cursor *string) (candidatePage, service.Outcome) {
	page := candidatePage{app: "OpenCode", adapterID: managedopencode.AdapterID, subjectNamespace: managedopencode.SubjectNamespace}
	profile, setup := manager.openCodeProbeProfile()
	if setup != "" {
		return page, failure("setup_required", setup)
	}
	probeCtx, cancel := boundedContext(ctx, controllerStartupTimeout)
	defer cancel()
	controller, finish, err := launchCatalogProbe(probeCtx, manager, profile, manager.openCodeRuntime.LaunchProbe)
	defer finish()
	if err != nil {
		return page, failure("provider_unavailable", "the OpenCode service could not be started")
	}
	native, err := controller.ListSessions(probeCtx, cursor)
	if err != nil {
		return page, failure("provider_unavailable", "OpenCode did not return a readable conversation list")
	}
	page.next = native.NextCursor
	for _, session := range native.Sessions {
		if !session.AdoptableRoot(profile.Workspace) {
			continue
		}
		page.rows = append(page.rows, candidateRow{id: session.ID, title: candidateTitle(session.Title), updatedAt: session.UpdatedAt})
	}
	return page, service.Outcome{}
}

// copilotCandidates reads one Copilot ACP session/list page for the
// project folder. Copilot CLI 1.0.95 (ACP agent 1.0.86) returned every session on one page with no
// cursor (2026-10-14); a cursor it returns goes back to the caller.
func (manager *NativeManager) copilotCandidates(ctx context.Context, cursor *string) (candidatePage, service.Outcome) {
	page := candidatePage{app: "Copilot", adapterID: acp.AdapterID, subjectNamespace: acp.SubjectNamespace}
	if manager.copilotRuntime == nil || manager.config.Workspace == "" {
		return page, failure("setup_required", "Copilot runtime or project workspace is unavailable")
	}
	profile, err := prepareRuntime(ctx, manager.copilotRuntime, config.Profile{Adapter: config.CopilotAdapterID, Workspace: manager.config.Workspace,
		Sandbox: "danger-full-access", ApprovalPolicy: "never"})
	if err != nil {
		return page, failure("setup_required", copilotFailureSummary("prepare Copilot", err))
	}
	probeCtx, cancel := boundedContext(ctx, controllerStartupTimeout)
	defer cancel()
	controller, finish, err := launchCatalogProbe(probeCtx, manager, profile, manager.copilotRuntime.LaunchProbe)
	defer finish()
	if err != nil {
		return page, failure("provider_unavailable", "Copilot ACP could not be started")
	}
	capabilities, err := controller.Initialize(probeCtx)
	if err != nil {
		return page, failure("provider_unavailable", "Copilot ACP could not be initialized")
	}
	if !capabilities.ListSessions || !capabilities.LoadSession {
		return page, failure("unsupported_configuration", "this Copilot version cannot list or load its conversations")
	}
	native, err := controller.ListSessionPage(probeCtx, profile.Workspace, cursor)
	if err != nil {
		return page, failure("provider_unavailable", "Copilot did not return a readable conversation list")
	}
	page.next = native.NextCursor
	for _, session := range native.Sessions {
		updated, err := time.Parse(time.RFC3339Nano, session.UpdatedAt)
		if err != nil {
			return page, failure("provider_unavailable", "Copilot listed a conversation without a readable time")
		}
		page.rows = append(page.rows, candidateRow{id: session.ID, title: candidateTitle(session.Title), updatedAt: updated})
	}
	return page, service.Outcome{}
}

// candidateTitle makes one display line: invalid UTF-8 and control
// characters go, whitespace runs become one space, and a long line is cut
// at a rune boundary with an ellipsis.
func candidateTitle(value string) string {
	var builder strings.Builder
	space := false
	for _, character := range strings.ToValidUTF8(value, "") {
		if unicode.IsSpace(character) {
			space = builder.Len() > 0
			continue
		}
		if unicode.IsControl(character) {
			continue
		}
		if space {
			builder.WriteByte(' ')
			space = false
		}
		builder.WriteRune(character)
	}
	title := builder.String()
	if utf8.RuneCountInString(title) <= maximumCandidateTitleRunes {
		return title
	}
	runes := []rune(title)
	return strings.TrimRightFunc(string(runes[:maximumCandidateTitleRunes-1]), unicode.IsSpace) + "…"
}
