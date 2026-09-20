//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package project

import "testing"

func TestBindingOwnerMustMatchCurrentUser(t *testing.T) {
	if err := validateBindingOwnerID(1000, 1000); err != nil {
		t.Fatalf("matching owner rejected: %v", err)
	}
	if err := validateBindingOwnerID(1001, 1000); err == nil {
		t.Fatal("wrong owner accepted")
	}
}
