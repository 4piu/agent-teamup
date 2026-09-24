package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	teamupopencode "github.com/4piu/agent-teamup/internal/connectors/opencode"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

const diagnosticsSchemaVersion = 1

type diagnosticsReport struct {
	SchemaVersion int                    `json:"schema_version"`
	Operation     string                 `json:"operation"`
	Outcome       string                 `json:"outcome"`
	Build         buildinfo.Info         `json:"build"`
	Project       diagnosticsProject     `json:"project"`
	Connectors    []diagnosticsConnector `json:"connectors"`
}

type diagnosticsProject struct {
	Detected  bool   `json:"detected"`
	ProjectID string `json:"project_id,omitempty"`
}

type diagnosticsConnector struct {
	AdapterID          string              `json:"adapter_id"`
	AdapterVersion     string              `json:"adapter_version"`
	SubjectNamespace   string              `json:"subject_namespace"`
	Harness            string              `json:"harness"`
	HarnessVersion     string              `json:"harness_version"`
	Platform           string              `json:"platform"`
	Surface            string              `json:"surface"`
	EvidenceStatus     string              `json:"evidence_status"`
	EvidenceDate       string              `json:"evidence_date"`
	InstallState       string              `json:"install_state"`
	AuthorizationState string              `json:"authorization_state"`
	Methods            []diagnosticsMethod `json:"methods"`
}

type diagnosticsMethod struct {
	MethodID        string `json:"method_id"`
	ContractVersion int64  `json:"contract_version"`
	SuccessBoundary string `json:"success_boundary"`
}

func runDiagnostics(args []string, stdout, stderr io.Writer) int {
	jsonOutput := len(args) == 1 && args[0] == "--json"
	if len(args) > 1 || len(args) == 1 && !jsonOutput {
		return usageError(stderr, "usage: teamup diagnostics [--json]")
	}
	report, detected := collectDiagnostics(context.Background(), ".")
	if err := writeDiagnostics(stdout, report, jsonOutput); err != nil {
		_, _ = fmt.Fprintln(stderr, "teamup: diagnostics: could not write output")
		return ExitFailure
	}
	if !detected {
		_, _ = fmt.Fprintln(stderr, "teamup: diagnostics: no valid Teamup project was detected")
		return ExitNotFoundConflict
	}
	return ExitOK
}

func collectDiagnostics(ctx context.Context, start string) (diagnosticsReport, bool) {
	report := diagnosticsReport{
		SchemaVersion: diagnosticsSchemaVersion,
		Operation:     "diagnostics",
		Outcome:       "failed",
		Build:         buildinfo.Current(),
		Connectors: []diagnosticsConnector{
			claudeDiagnostics(claude.Evidence()),
			codexDiagnostics(codex.Evidence()),
			copilotDiagnostics(copilot.Evidence()),
			opencodeDiagnostics(teamupopencode.Evidence()),
		},
	}
	sort.Slice(report.Connectors, func(left, right int) bool {
		return report.Connectors[left].AdapterID < report.Connectors[right].AdapterID
	})
	selected, err := project.Discover(ctx, start)
	if err != nil {
		return report, false
	}
	report.Project = diagnosticsProject{Detected: true, ProjectID: selected.Binding.ProjectID}
	for index := range report.Connectors {
		connector := &report.Connectors[index]
		permission := httpapi.AgentAdapterPermission{
			AdapterID: connector.AdapterID, AdapterVersion: connector.AdapterVersion,
			SubjectNamespace: connector.SubjectNamespace,
		}
		connector.AuthorizationState = string(runtimecore.InspectAgentAdapterAuthorization(selected.Root, selected.Binding.ProjectID, permission))
		switch connector.AdapterID {
		case codex.AdapterID:
			connector.InstallState = string(codex.InspectBootstrap(selected.Root))
		case claude.AdapterID:
			connector.InstallState = string(claude.InspectBootstrap(selected.Root))
		case copilot.AdapterID:
			connector.InstallState = string(copilot.InspectBootstrap(selected.Root))
		case teamupopencode.AdapterID:
			connector.InstallState = string(teamupopencode.InspectBootstrap(selected.Root))
		}
	}
	report.Outcome = "succeeded"
	return report, true
}

func claudeDiagnostics(profile claude.ProfileEvidence) diagnosticsConnector {
	methods := make([]diagnosticsMethod, len(profile.Methods))
	for index, method := range profile.Methods {
		methods[index] = diagnosticsMethod(method)
	}
	return newDiagnosticsConnector(profile.AdapterID, profile.AdapterVersion, profile.SubjectNamespace,
		profile.Harness, profile.HarnessVersion, profile.Platform, profile.Surface,
		profile.EvidenceStatus, profile.EvidenceDate, methods)
}

func codexDiagnostics(profile codex.ProfileEvidence) diagnosticsConnector {
	methods := make([]diagnosticsMethod, len(profile.Methods))
	for index, method := range profile.Methods {
		methods[index] = diagnosticsMethod(method)
	}
	return newDiagnosticsConnector(profile.AdapterID, profile.AdapterVersion, profile.SubjectNamespace,
		profile.Harness, profile.HarnessVersion, profile.Platform, profile.Surface,
		profile.EvidenceStatus, profile.EvidenceDate, methods)
}

func copilotDiagnostics(profile copilot.ProfileEvidence) diagnosticsConnector {
	methods := make([]diagnosticsMethod, len(profile.Methods))
	for index, method := range profile.Methods {
		methods[index] = diagnosticsMethod(method)
	}
	return newDiagnosticsConnector(profile.AdapterID, profile.AdapterVersion, profile.SubjectNamespace,
		profile.Harness, profile.HarnessVersion, profile.Platform, profile.Surface,
		profile.EvidenceStatus, profile.EvidenceDate, methods)
}

func opencodeDiagnostics(profile teamupopencode.ProfileEvidence) diagnosticsConnector {
	methods := make([]diagnosticsMethod, len(profile.Methods))
	for index, method := range profile.Methods {
		methods[index] = diagnosticsMethod(method)
	}
	return newDiagnosticsConnector(profile.AdapterID, profile.AdapterVersion, profile.SubjectNamespace,
		profile.Harness, profile.HarnessVersion, profile.Platform, profile.Surface,
		profile.EvidenceStatus, profile.EvidenceDate, methods)
}

func newDiagnosticsConnector(adapterID, adapterVersion, subjectNamespace, harness,
	harnessVersion, platform, surface, evidenceStatus, evidenceDate string,
	methods []diagnosticsMethod,
) diagnosticsConnector {
	sort.Slice(methods, func(left, right int) bool {
		if methods[left].MethodID != methods[right].MethodID {
			return methods[left].MethodID < methods[right].MethodID
		}
		return methods[left].ContractVersion < methods[right].ContractVersion
	})
	return diagnosticsConnector{
		AdapterID: adapterID, AdapterVersion: adapterVersion, SubjectNamespace: subjectNamespace,
		Harness: harness, HarnessVersion: harnessVersion, Platform: platform, Surface: surface,
		EvidenceStatus: evidenceStatus, EvidenceDate: evidenceDate,
		InstallState: "unknown", AuthorizationState: "unknown", Methods: methods,
	}
}

func writeDiagnostics(output io.Writer, report diagnosticsReport, jsonOutput bool) error {
	var data []byte
	if jsonOutput {
		encoded, err := json.Marshal(report)
		if err != nil {
			return err
		}
		data = append(encoded, '\n')
	} else {
		var text strings.Builder
		_, _ = fmt.Fprintf(&text, "Teamup diagnostics (schema %d)\n", report.SchemaVersion)
		_, _ = fmt.Fprintf(&text, "Build: %s %s (commit %s, built %s)\n", report.Build.Name,
			report.Build.Version, report.Build.Commit, report.Build.BuildTime)
		if report.Project.Detected {
			_, _ = fmt.Fprintf(&text, "Project: %s\n", report.Project.ProjectID)
		} else {
			_, _ = fmt.Fprintln(&text, "Project: not detected")
		}
		_, _ = fmt.Fprintln(&text, "Connector evidence:")
		for _, connector := range report.Connectors {
			_, _ = fmt.Fprintf(&text, "- %s/%s: install %s; authorization %s\n",
				connector.AdapterID, connector.AdapterVersion, connector.InstallState, connector.AuthorizationState)
			_, _ = fmt.Fprintf(&text, "  Profile: %s %s on %s; %s evidence dated %s; %s\n",
				connector.Harness, connector.HarnessVersion, connector.Platform, connector.EvidenceStatus,
				connector.EvidenceDate, connector.Surface)
			for _, method := range connector.Methods {
				_, _ = fmt.Fprintf(&text, "  Method: %s v%d — %s\n", method.MethodID,
					method.ContractVersion, method.SuccessBoundary)
			}
		}
		data = []byte(text.String())
	}
	written, err := output.Write(data)
	if err == nil && written != len(data) {
		return io.ErrShortWrite
	}
	return err
}
