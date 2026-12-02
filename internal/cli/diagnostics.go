package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/configprovider"
	teamupantigravity "github.com/4piu/agent-teamup/internal/connectors/antigravity"
	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	teamupopencode "github.com/4piu/agent-teamup/internal/connectors/opencode"
	"github.com/4piu/agent-teamup/internal/diskusage"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/opencodebootstrap"
)

const diagnosticsSchemaVersion = 1

type diagnosticsReport struct {
	Storage       any                    `json:"storage,omitempty"`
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
	AdapterID        string             `json:"adapter_id"`
	AdapterVersion   string             `json:"adapter_version"`
	SubjectNamespace string             `json:"subject_namespace"`
	Harness          string             `json:"harness"`
	HarnessVersion   string             `json:"harness_version"`
	Platform         string             `json:"platform"`
	Surface          string             `json:"surface"`
	EvidenceStatus   string             `json:"evidence_status"`
	EvidenceDate     string             `json:"evidence_date"`
	InstallState     string             `json:"install_state"`
	NativeRoutes     []diagnosticsRoute `json:"native_routes"`
	// PermissionRule is the Antigravity user setting that lets Teamup's tools
	// run without a prompt (spec AB-20); other connectors have none.
	PermissionRule *diagnosticsRule `json:"permission_rule,omitempty"`
}

type diagnosticsRule struct {
	File    string `json:"file"`
	Present bool   `json:"present"`
}

type diagnosticsRoute struct {
	Route           string `json:"route"`
	SuccessBoundary string `json:"success_boundary"`
}

func runDiagnostics(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "profile" {
		return runDiagnosticsProfile(args[1:], stdout, stderr)
	}
	jsonOutput := len(args) == 1 && args[0] == "--json"
	if len(args) > 1 || len(args) == 1 && !jsonOutput {
		return usageError(stderr, "usage: teamup check [--json]")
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
			antigravityDiagnostics(teamupantigravity.Evidence()),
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
	policy := configprovider.SavedSettings(selected.Root)
	size, measureErr := diskusage.Attachments(selected.Root)
	if measureErr != nil {
		report.Storage = map[string]string{"error": measureErr.Error()}
	} else {
		report.Storage = diskusage.Storage{AttachmentsBytes: size, AttachmentsWarnBytes: policy.AttachmentsWarnBytes}
	}

	for index := range report.Connectors {
		connector := &report.Connectors[index]
		connector.InstallState, connector.PermissionRule = inspectConnector(selected, connector.AdapterID, "")
	}
	report.Outcome = "succeeded"
	return report, true
}

var connectorAdapters = map[string]string{
	"claude":      claude.AdapterID,
	"codex":       codex.AdapterID,
	"copilot":     copilot.AdapterID,
	"opencode":    teamupopencode.AdapterID,
	"antigravity": teamupantigravity.ByocAdapterID,
}

// ConnectorInstalled uses the same install checks as the check command.
func ConnectorInstalled(selected project.Project, harness, launcher string) bool {
	state, _ := inspectConnector(selected, connectorAdapters[harness], launcher)
	return state == "installed"
}

func inspectConnector(selected project.Project, adapterID, launcher string) (string, *diagnosticsRule) {
	switch adapterID {
	case codex.AdapterID:
		return string(codex.InspectBootstrap(selected.Root)), nil
	case claude.AdapterID:
		return string(claude.InspectBootstrap(selected.Root)), nil
	case copilot.AdapterID:
		return string(copilot.InspectBootstrap(selected.Root)), nil
	case teamupopencode.AdapterID:
		return string(opencodebootstrap.InspectBootstrap(selected.Root)), nil
	case teamupantigravity.ByocAdapterID:
		var launcherErr error
		if launcher == "" {
			launcher, launcherErr = connectorManagerExecutable(selected.Root)
		}
		if home, err := os.UserHomeDir(); err == nil && launcherErr == nil {
			inspection := teamupantigravity.InspectSetup(selected.Root, home, launcher, selected.Binding.ProjectID)
			rule := &diagnosticsRule{File: inspection.RuleFile, Present: inspection.RulePresent}
			return string(inspection.State), rule
		}
		return string(teamupantigravity.InstallInvalid), nil
	default:
		return "", nil
	}
}

func claudeDiagnostics(profile claude.ProfileEvidence) diagnosticsConnector {
	routes := make([]diagnosticsRoute, len(profile.NativeRoutes))
	for index, route := range profile.NativeRoutes {
		routes[index] = diagnosticsRoute(route)
	}
	return newDiagnosticsConnector(profile.AdapterID, profile.AdapterVersion, profile.SubjectNamespace,
		profile.Harness, profile.HarnessVersion, profile.Platform, profile.Surface,
		profile.EvidenceStatus, profile.EvidenceDate, routes)
}

func codexDiagnostics(profile codex.ProfileEvidence) diagnosticsConnector {
	routes := make([]diagnosticsRoute, len(profile.NativeRoutes))
	for index, route := range profile.NativeRoutes {
		routes[index] = diagnosticsRoute(route)
	}
	return newDiagnosticsConnector(profile.AdapterID, profile.AdapterVersion, profile.SubjectNamespace,
		profile.Harness, profile.HarnessVersion, profile.Platform, profile.Surface,
		profile.EvidenceStatus, profile.EvidenceDate, routes)
}

func copilotDiagnostics(profile copilot.ProfileEvidence) diagnosticsConnector {
	routes := make([]diagnosticsRoute, len(profile.NativeRoutes))
	for index, route := range profile.NativeRoutes {
		routes[index] = diagnosticsRoute(route)
	}
	return newDiagnosticsConnector(profile.AdapterID, profile.AdapterVersion, profile.SubjectNamespace,
		profile.Harness, profile.HarnessVersion, profile.Platform, profile.Surface,
		profile.EvidenceStatus, profile.EvidenceDate, routes)
}

func opencodeDiagnostics(profile teamupopencode.ProfileEvidence) diagnosticsConnector {
	routes := make([]diagnosticsRoute, len(profile.NativeRoutes))
	for index, route := range profile.NativeRoutes {
		routes[index] = diagnosticsRoute(route)
	}
	return newDiagnosticsConnector(profile.AdapterID, profile.AdapterVersion, profile.SubjectNamespace,
		profile.Harness, profile.HarnessVersion, profile.Platform, profile.Surface,
		profile.EvidenceStatus, profile.EvidenceDate, routes)
}

func antigravityDiagnostics(profile teamupantigravity.ProfileEvidence) diagnosticsConnector {
	routes := make([]diagnosticsRoute, len(profile.NativeRoutes))
	for index, route := range profile.NativeRoutes {
		routes[index] = diagnosticsRoute(route)
	}
	return newDiagnosticsConnector(profile.AdapterID, profile.AdapterVersion, profile.SubjectNamespace,
		profile.Harness, profile.HarnessVersion, profile.Platform, profile.Surface,
		profile.EvidenceStatus, profile.EvidenceDate, routes)
}

func newDiagnosticsConnector(adapterID, adapterVersion, subjectNamespace, harness,
	harnessVersion, platform, surface, evidenceStatus, evidenceDate string,
	routes []diagnosticsRoute,
) diagnosticsConnector {
	sort.Slice(routes, func(left, right int) bool { return routes[left].Route < routes[right].Route })
	return diagnosticsConnector{
		AdapterID: adapterID, AdapterVersion: adapterVersion, SubjectNamespace: subjectNamespace,
		Harness: harness, HarnessVersion: harnessVersion, Platform: platform, Surface: surface,
		EvidenceStatus: evidenceStatus, EvidenceDate: evidenceDate,
		InstallState: "unknown", NativeRoutes: routes,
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

		switch storage := report.Storage.(type) {
		case diskusage.Storage:
			if storage.AttachmentsBytes > storage.AttachmentsWarnBytes {
				fmt.Fprintln(&text, diskusage.Notice(storage.AttachmentsBytes))
			}
		case map[string]string:
			fmt.Fprintf(&text, "Couldn't measure attachments: %s.\n", storage["error"])
		}
		_, _ = fmt.Fprintln(&text, "Connector evidence:")
		for _, connector := range report.Connectors {
			_, _ = fmt.Fprintf(&text, "- %s/%s: install %s\n",
				connector.AdapterID, connector.AdapterVersion, connector.InstallState)
			_, _ = fmt.Fprintf(&text, "  Profile: %s %s on %s; %s evidence dated %s; %s\n",
				connector.Harness, connector.HarnessVersion, connector.Platform, connector.EvidenceStatus,
				connector.EvidenceDate, connector.Surface)
			for _, route := range connector.NativeRoutes {
				_, _ = fmt.Fprintf(&text, "  Native route: %s — %s\n", route.Route, route.SuccessBoundary)
			}
			if connector.PermissionRule != nil {
				if connector.PermissionRule.Present {
					_, _ = fmt.Fprintf(&text, "  Permission rule: %s in %s\n", teamupantigravity.PermissionRule, connector.PermissionRule.File)
				} else {
					_, _ = fmt.Fprintf(&text, "  Permission rule: missing from %s\n", connector.PermissionRule.File)
				}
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
