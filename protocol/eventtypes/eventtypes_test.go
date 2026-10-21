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
	for name, resource := range map[string]Resource{
		"variable with fixed type":   {Type: "binding", VariableType: true},
		"variable with fixed prefix": {IDPrefix: "bnd", VariableType: true},
		"fixed without type":         {},
	} {
		if resource.Valid() {
			t.Fatalf("%s accepted invalid marker combination: %+v", name, resource)
		}
	}
}
