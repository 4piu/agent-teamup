package configprovider

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
)

func TestPKGCHECKLoadSerializedWithReloadAndWrite(t *testing.T) {
	root := newRoot(t)
	put(t, root, "settings.json", minimal)
	var selection sync.Map
	selection.Store("fixture.service", "old")
	var notifications []Change
	p, problems := Open(root, Options{
		PluginSelections: func() (map[string]string, error) {
			v, _ := selection.Load("fixture.service")
			return map[string]string{"fixture.service": v.(string)}, nil
		},
		OnChange: func(change Change, _, _ State) { notifications = append(notifications, change) },
	})
	if p == nil || len(problems) > 0 {
		t.Fatal(problems)
	}
	put(t, root, "plugins/fixture.service.json", `{"state_dir":"new"}`)
	selection.Store("fixture.service", "new")
	if result := p.LoadPlugin("fixture.service", false); !result.Applied || p.FilesEdited() {
		t.Fatalf("initial new selection was not loaded: %+v", result)
	}
	notifications = nil
	put(t, root, "plugins/fixture.service.json", `{"state_dir":"newer"}`)
	selection.Store("fixture.service", "newer")
	oldRevision := p.Current().Revision
	start := make(chan struct{})
	var wg sync.WaitGroup
	var writeErr error
	var writeProblems []Problem
	wg.Add(3)
	go func() { defer wg.Done(); <-start; p.LoadPlugin("fixture.service", false) }()
	go func() { defer wg.Done(); <-start; p.Reload() }()
	go func() {
		defer wg.Done()
		<-start
		_, writeProblems, writeErr = p.WriteSection("settings", oldRevision, map[string]json.RawMessage{"excerpt_bytes": json.RawMessage("300")})
	}()
	close(start)
	wg.Wait()
	if writeErr != nil && !errors.Is(writeErr, ErrEdited) && !errors.Is(writeErr, ErrStale) {
		t.Fatal(writeErr)
	}
	if len(writeProblems) > 0 {
		t.Fatal(writeProblems)
	}
	state := p.Current()
	if got := string(state.Plugins["fixture.service"]); got != `{"state_dir":"newer"}` {
		t.Fatalf("loaded section %q", got)
	}
	if p.FilesEdited() || state.Revision != Revision(state.Files()) {
		t.Fatalf("inconsistent state: %+v", state)
	}
	if len(notifications) != 1 {
		t.Fatalf("one load expected, got %d: %v", len(notifications), notifications)
	}
	if notifications[0].Revision != state.Revision {
		t.Fatal(fmt.Sprint(notifications))
	}
}

func TestPKGCHECKUnchangedLoadDoesNotNotify(t *testing.T) {
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprint("own file=", own), func(t *testing.T) {
			root := newRoot(t)
			if own {
				put(t, root, "plugins/fixture.service.json", `{"state_dir":"same"}`)
			}
			selected := "v1"
			notifications := 0
			p, problems := Open(root, Options{PluginSelections: func() (map[string]string, error) { return map[string]string{"fixture.service": selected}, nil }, OnChange: func(Change, State, State) { notifications++ }})
			if p == nil || len(problems) > 0 {
				t.Fatal(problems)
			}
			revision := p.Current().Revision
			for _, force := range []bool{true, false} {
				selected += "next"
				result := p.LoadPlugin("fixture.service", force)
				if result.Applied || notifications != 0 || p.Current().Revision != revision {
					t.Fatalf("unchanged load applied: %+v notifications=%d", result, notifications)
				}
			}
			if result := p.LoadPlugin("fixture.service", true); result.Applied || notifications != 0 {
				t.Fatal("identical reinstall notified")
			}
			if p.FilesEdited() {
				t.Fatal("unchanged load left edited files")
			}
			if own {
				put(t, root, "plugins/fixture.service.json", `{"state_dir":"edited"}`)
				if result := p.LoadPlugin("fixture.service", true); !result.Applied || notifications != 1 {
					t.Fatalf("hand edit wasn't applied: %+v", result)
				}
			}
		})
	}
}
