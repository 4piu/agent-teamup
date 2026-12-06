package codexadapter

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"sync"
	"testing"
	"time"
)

func TestUsageWarnCodexReadsAndPushesShareBucketMerge(t *testing.T) {
	n := &notifyingNative{fakeNative: fake(), notices: make(chan codex.Notification)}
	var read func([]codex.RuntimeLimitWindow)
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(_ context.Context, o codex.LaunchOptions) (Native, error) { read = o.Usage; return n, nil }}
	l := adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: threadID}, Folder: "/folder"}
	events, err := a.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), l.Subject)
	next := func() adapter.Event {
		select {
		case e := <-events:
			return e
		case <-time.After(time.Second):
			t.Fatal("no event")
			return adapter.Event{}
		}
	}
	if e := next(); e.Kind != adapter.Idle {
		t.Fatal(e)
	}
	if read == nil {
		t.Fatal("managed launch didn't enable readings")
	}
	read([]codex.RuntimeLimitWindow{window("codex", "primary", 300, 42, nil), window("other", "primary", 10080, 24, nil)})
	if e := next(); e.Kind != adapter.Limits || len(e.Windows) != 2 {
		t.Fatal(e)
	}
	n.notices <- codex.Notification{Sequence: 1, ObservedAt: time.Now().UTC(), Method: "account/rateLimits/updated", Params: json.RawMessage(fullPush)}
	if e := next(); e.Kind != adapter.Limits || len(e.Windows) != 3 || e.Windows[2].BucketID != "other" {
		t.Fatal(e)
	}
	read([]codex.RuntimeLimitWindow{window("codex", "primary", 300, 60, nil)})
	if e := next(); e.Kind != adapter.Limits || len(e.Windows) != 2 || e.Windows[0].UsedPercent != 60 {
		t.Fatal(e)
	}
}

func TestUsageWarnCodexConcurrentBucketsPublishWholeSets(t *testing.T) {
	b := &limitBuckets{}
	var wg sync.WaitGroup
	count := 0
	publish := func(e adapter.Event) {
		count++
		if e.Kind != adapter.Limits {
			t.Error(e)
		}
	}
	for i := 0; i < 50; i++ {
		wg.Go(func() { b.publish([]codex.RuntimeLimitWindow{window("codex", "primary", 300, 42, nil)}, publish) })
	}
	wg.Wait()
	if count != 50 {
		t.Fatal(count)
	}
}
