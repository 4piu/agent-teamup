// Package buildinfo exposes metadata injected when the teamup executable is built.
package buildinfo

const Name = "teamup"

// These values may be replaced with -ldflags at release build time.
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildTime = "unknown"
)

// Info is the stable machine-readable version document.
type Info struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
}

// Current returns a copy of the current build metadata.
func Current() Info {
	return Info{
		Name:      Name,
		Version:   Version,
		Commit:    Commit,
		BuildTime: BuildTime,
	}
}

// Identity is what two builds are compared by: the source revision and
// whether that revision can be trusted to name one exact tree.
type Identity struct {
	Revision string `json:"revision"`
	Dirty    bool   `json:"dirty"`
}

// CurrentIdentity names this build. A release build is stamped with its full
// commit; anything else (an unstamped dev build, a local build with a
// shortened or marked commit) is Dirty, because its revision does not pin
// the source it was built from.
func CurrentIdentity() Identity {
	return Identity{Revision: Commit, Dirty: !cleanRevision(Commit)}
}

func cleanRevision(value string) bool {
	if len(value) != 40 {
		return false
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// CompareIdentity says how two builds relate: "same" for an identical clean
// revision, "different" for two clean, known and unequal revisions, and
// "unknown" whenever either side is dirty, unreported or not a revision.
func CompareIdentity(server Identity, connector *Identity) string {
	if connector == nil || server.Dirty || connector.Dirty || !cleanRevision(server.Revision) || !cleanRevision(connector.Revision) {
		return "unknown"
	}
	if server.Revision == connector.Revision {
		return "same"
	}
	return "different"
}
