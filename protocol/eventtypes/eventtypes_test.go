package eventtypes

import "testing"

func TestServiceResourceUpdatedUsesTheManifestDeclaredType(t *testing.T) {
	resource, ok := ResourceFor("service.resource.updated")
	if !ok || !resource.VariableType || resource.Type != "" || resource.IDPrefix != "" {
		t.Fatalf("service resource registry entry = %+v, %v", resource, ok)
	}
	for name, resource := range public {
		if resource.Type == "resource" {
			t.Fatalf("%s retains the placeholder resource type", name)
		}
		if resource.VariableType && name != "service.resource.updated" {
			t.Fatalf("unexpected variable-type event %s", name)
		}
	}
}
