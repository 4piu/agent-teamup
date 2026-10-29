package eventtypes

import "testing"

func TestWorkerEventEnvelopes(t *testing.T) {
	for name, want := range map[string]Resource{
		"host.updated":   {Type: "host", IDPrefix: "svc"},
		"worker.state":   {Type: "member", IDPrefix: "mem"},
		"worker.command": {Type: "member", IDPrefix: "mem"},
	} {
		got, ok := ResourceFor(name)
		if !ok || got != want {
			t.Errorf("%s: got %+v, %v; want %+v", name, got, ok, want)
		}
	}
}
