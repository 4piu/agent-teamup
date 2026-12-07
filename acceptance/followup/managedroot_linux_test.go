//go:build acceptance && workerhost && linux

package followup

import "testing"

func TestHostLaunchCarriesProject(t *testing.T) {
	testMANAGEDROOTA4HostLaunchCarriesProject(t)
}
