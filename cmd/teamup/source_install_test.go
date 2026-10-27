package main

import "testing"

func TestParseInstallFromSelectors(t *testing.T) {
	got, ok, err := parseFrom([]string{"--from", "/checkout", "--core", "--plugin", "webui", "--confirm-protected"})
	if err != nil || !ok || got.source != "/checkout" || !got.core || !got.confirm || len(got.plugins) != 1 || got.plugins[0] != "webui" {
		t.Fatalf("parseFrom = %#v, %v, %v", got, ok, err)
	}
	if _, ok, err := parseFrom([]string{"/tmp/core"}); err != nil || ok {
		t.Fatalf("prebuilt parse = %v, %v", ok, err)
	}
}

func TestUnsupportedSourceKindsFailBeforeInspection(t *testing.T) {
	for _, source := range []string{"git:x@y", "release:1.0"} {
		if _, err := inspectSource(source); err == nil || err.Error() != "This source isn't supported yet. Use --from <folder>." {
			t.Fatalf("inspectSource(%q) = %v", source, err)
		}
	}
}
