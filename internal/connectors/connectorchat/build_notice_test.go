package connectorchat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/buildinfo"
)

func TestWithConnectorBuildAddsOnlyTheReport(t *testing.T) {
	profile := Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/v1", DisplayPrefix: "Fixture", Description: "Fixture conversation"}
	body, err := BootstrapBody(profile, "11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "connector_build") {
		t.Fatalf("the base body (also the join body) carries a report: %s", body)
	}
	reported, err := WithConnectorBuild(body, buildinfo.Identity{Revision: "0123456789abcdef0123456789abcdef01234567", Dirty: true})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if json.Unmarshal(reported, &fields) != nil {
		t.Fatalf("body=%s", reported)
	}
	build, _ := fields["connector_build"].(map[string]any)
	if build["revision"] != "0123456789abcdef0123456789abcdef01234567" || build["dirty"] != true || len(build) != 2 || fields["subject_value"] != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("report=%v fields=%v", build, fields)
	}
	managed := ManagedContext{SessionHandle: "secret", SubjectNamespace: "fixture/v1", SubjectValue: "11111111-1111-4111-8111-111111111111",
		Owner: ManagedControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: "binding-one", AcquisitionID: "acquisition-one", Revision: 1, EffectAuthority: EffectAuthority{CommandID: "cmd_fixture", Epoch: 1}}}
	managedBody, err := BootstrapBodyWithManagedContext(profile, managed.SubjectValue, &managed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WithConnectorBuild(managedBody, buildinfo.Identity{Revision: "x"}); err == nil {
		t.Fatal("a managed route reported a connector build")
	}
}

type buildNoticeHolder struct {
	pending  *BuildNotice
	consumed int
}

func (holder *buildNoticeHolder) PendingConnectorBuildNotice() *BuildNotice { return holder.pending }
func (holder *buildNoticeHolder) ConsumeConnectorBuildNotice(shown *BuildNotice) bool {
	if holder.pending == nil || shown == nil {
		return false
	}
	holder.pending, holder.consumed = nil, holder.consumed+1
	return true
}

// The notice rides on a complete result that has room for it, is spent only
// after delivery, and is never forced into a full, oversized or policy read.
func TestDecorateBuildNotice(t *testing.T) {
	p := renderTestPresentation()
	p.MaxBytes = 8192
	holder := &buildNoticeHolder{pending: &BuildNotice{Text: ConnectorBuildNotice, SessionGeneration: 3}}
	base := RenderedMailbox{Text: "inbox text"}
	result, err := DecorateBuildNotice(base, holder, p)
	if err != nil || result.Text != "inbox text\n\n"+ConnectorBuildNotice || result.PresentedBuildNotice == nil || result.PresentedBuildNotice.SessionGeneration != 3 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if holder.pending == nil {
		t.Fatal("decoration drained the notice before delivery")
	}
	ConsumePresentedBuildNotice(holder, result.PresentedBuildNotice)
	if holder.pending != nil || holder.consumed != 1 {
		t.Fatalf("not spent: %+v", holder)
	}
	if again, _ := DecorateBuildNotice(base, holder, p); again.Text != base.Text || again.PresentedBuildNotice != nil {
		t.Fatalf("a spent notice came back: %+v", again)
	}
	// Nothing to add, or nowhere to hold it: unchanged.
	for name, source := range map[string]any{"nil source": nil, "not a source": struct{}{}, "no pending": &buildNoticeHolder{}} {
		if got, err := DecorateBuildNotice(base, source, p); err != nil || got.Text != base.Text || got.PresentedBuildNotice != nil {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	// No room: left pending for a later result.
	full := &buildNoticeHolder{pending: &BuildNotice{Text: ConnectorBuildNotice}}
	tight := p
	tight.MaxBytes, _ = p.EncodedSize(base.Text)
	if got, err := DecorateBuildNotice(base, full, tight); err != nil || got.Text != base.Text || got.PresentedBuildNotice != nil || full.pending == nil {
		t.Fatalf("a full result grew: %+v %v", got, err)
	}
	if got, err := DecorateBuildNotice(RenderedMailbox{Text: "x", Oversized: true}, full, p); err != nil || got.PresentedBuildNotice != nil {
		t.Fatalf("an oversized result carried it: %+v %v", got, err)
	}
}
