// Package antigravity is Teamup's managed connector for Antigravity workers
// (host.md §29, AG-3): a stdio MCP server that Antigravity starts from the
// entry the session manager gives it in session/load. It serves the tools
// and instructions of the OpenCode managed connector under its own name.
package antigravity

import (
	"context"
	"io"
	"regexp"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/4piu/agent-teamup/internal/connectors/opencode"
)

const (
	AdapterID        = "antigravity-acp"
	AdapterVersion   = "1"
	SubjectNamespace = "antigravity"
	ServerName       = "teamup-antigravity"
	AppName          = "Antigravity"
	// EnvironmentText is what a connector started without the host's managed
	// variables says (exit 2).
	EnvironmentText = "Managed Antigravity needs the agent manager's launch environment."
)

var sessionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidSession reports whether value is an Antigravity session ID, the part of
// the managed subject after "antigravity:".
func ValidSession(value string) bool { return sessionID.MatchString(value) }

// RunManagedMCP serves the managed connector until the managed link or stdin closes.
func RunManagedMCP(ctx context.Context, stdin io.Reader, stdout io.Writer, launch managedlink.Launch, projectRoot string) error {
	return opencode.RunManagedMCPFor(ctx, stdin, stdout, launch, projectRoot, opencode.ManagedApp{
		ServerName: ServerName, AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace, AppName: AppName, ServeFirst: true,
	})
}
