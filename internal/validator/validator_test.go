package validator

import (
	"testing"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

func TestMissingModulesUsesPresence(t *testing.T) {
	inv := &ppu.Inventory{
		Modules: map[string]string{
			ppu.ModulePCI:     "", // loaded but no version attribute
			ppu.ModuleXPU:     "2.3.1",
			ppu.ModulePeerMem: "1.1.0",
		},
		ModulesPresent: map[string]bool{
			ppu.ModulePCI:     true,
			ppu.ModuleXPU:     true,
			ppu.ModulePeerMem: false,
		},
	}
	missing := MissingModules(inv)
	if len(missing) != 1 || missing[0] != ppu.ModulePeerMem {
		t.Fatalf("missing = %v, want [%s]", missing, ppu.ModulePeerMem)
	}
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		have, want string
		ok         bool
	}{
		{"2.3.1-r684ce111119", "2.3.1", true},
		{"2.3.0", "2.3.1", false},
		{"2.4", "2.3.1", true},
		{"v2.3.1", "2.3.1", true},
		{"", "", true},
	}
	for _, c := range cases {
		if got := versionAtLeast(c.have, c.want); got != c.ok {
			t.Errorf("versionAtLeast(%q,%q) = %v, want %v", c.have, c.want, got, c.ok)
		}
	}
}

func TestPreflightRealNode(t *testing.T) {
	inv := &ppu.Inventory{
		DriverVersion: "2.3.1-r684ce111119",
		Modules: map[string]string{
			ppu.ModulePCI:     "2.3.1",
			ppu.ModuleXPU:     "2.3.1-r684ce111119",
			ppu.ModulePeerMem: "1.1.0",
		},
		ModulesPresent: map[string]bool{
			ppu.ModulePCI: true, ppu.ModuleXPU: true, ppu.ModulePeerMem: true,
		},
		Devices: []ppu.Device{
			{UUID: "GPU-1", Health: ppu.HealthHealthy, DevNodes: []string{"/dev/alixpu_ppu0"}},
		},
		PCIDevices: []ppu.PCIDevice{{BDF: "0000:4d:00.0"}},
	}
	r := Preflight(inv, "2.3.1")
	if !r.OK() {
		t.Fatalf("preflight failed: %s", r.FirstFailure())
	}
}
