// Package buildinfo exposes metadata injected when the teamup executable is built.
package buildinfo

import "runtime/debug"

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
// commit. A development build isn't stamped, so Go's embedded VCS settings
// (vcs.revision, vcs.modified) name its tree. A revision that no source can
// pin to one clean tree is Dirty, and Dirty never compares as same or
// different.
func CurrentIdentity() Identity {
	var settings []debug.BuildSetting
	if info, ok := debug.ReadBuildInfo(); ok {
		settings = info.Settings
	}
	return identityFrom(Commit, settings)
}

// identityFrom interprets the ldflag commit and the embedded VCS settings.
//
//   - A stamped full commit is the revision. If the build also embeds VCS
//     settings, a modified tree or a different revision makes it Dirty: the
//     stamp then doesn't name the tree that was built. A release built with
//     -buildvcs=false has none, and the stamp stands alone.
//   - An unstamped build takes vcs.revision when it is a full commit and the
//     tree is explicitly unmodified. Anything else is Dirty.
func identityFrom(commit string, settings []debug.BuildSetting) Identity {
	var revision, modified string
	for _, setting := range settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value
		}
	}
	if cleanRevision(commit) {
		if revision != "" && (revision != commit || modified != "false") {
			return Identity{Revision: commit, Dirty: true}
		}
		return Identity{Revision: commit}
	}
	if cleanRevision(revision) {
		return Identity{Revision: revision, Dirty: modified != "false"}
	}
	return Identity{Revision: commit, Dirty: true}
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
