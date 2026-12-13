package exporter

import (
	"os"
	"strings"
	"testing"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

func TestRenderRealMetrics(t *testing.T) {
	s := Snapshot{
		Inventory: &ppu.Inventory{
			DriverVersion: "2.3.1-r684ce111119",
			SMIAvailable:  true,
			Devices: []ppu.Device{{
				Index: 0, UUID: "GPU-1", BDF: "0000:4d:00.0", Model: "ZW-M890P",
				MemoryMiB: 147456, MemoryUsedMiB: 1, MemoryFreeMiB: 147455,
				UtilizationPct: 0, TemperatureC: 38, MemoryTemperatureC: 41,
				PowerW: 218.10, SMClockMHz: 1300, MemClockMHz: 1600,
				Health: ppu.HealthHealthy,
			}},
		},
	}
	out := render(s, "worker-node")

	for _, want := range []string{
		`DCGM_FI_DEV_FB_TOTAL{gpu="0",UUID="GPU-1",pci_bus_id="00000000:4D:00.0",pci_bus_id_short="0000:4d:00.0",device="nvidia0",modelName="ZW-M890P",hostname="worker-node"`,
		`DCGM_FI_DEV_POWER_USAGE`,
		`DCGM_FI_DEV_SM_CLOCK`,
		`DCGM_FI_DEV_GPU_TEMP`,
		`DCGM_FI_DEV_APP_SM_CLOCK`,
		`DCGM_FI_DEV_PCIE_LINK_WIDTH`,
		`DCGM_FI_DEV_RETIRED_SBE`,
		`DCGM_FI_DEV_CLOCK_THROTTLE_REASONS`,
		`DCGM_FI_DEV_BAR1_USED`,
		`DCGM_CUSTOM_DEV_FB_TOTAL`,
		`DCGM_CUSTOM_DEV_FB_ALLOCATED`,
		`DCGM_FI_DEV_COUNT`,
		`ppu_exporter_up 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q\n%s", want, out)
		}
	}
}

func TestRenderNoSMIDoesNotEmitZeroMetrics(t *testing.T) {
	s := Snapshot{Inventory: &ppu.Inventory{
		Devices: []ppu.Device{{Index: 0, UUID: "GPU-1", Health: ppu.HealthHealthy}},
	}}
	out := render(s, "node")
	if strings.Contains(out, "DCGM_FI_DEV_FB_TOTAL") {
		t.Errorf("per-device metrics must be absent without SMI:\n%s", out)
	}
	if !strings.Contains(out, "ppu_smi_available 0") {
		t.Errorf("missing smi_available=0:\n%s", out)
	}
}

func TestRenderAllocationMetrics(t *testing.T) {
	s := Snapshot{
		Inventory:     &ppu.Inventory{Devices: []ppu.Device{{Index: 0, UUID: "GPU-1", Health: ppu.HealthHealthy}}},
		AllocatedPPUs: 1,
		FreePPUs:      7,
	}
	out := render(s, "node")
	for _, want := range []string{
		`allocated_num_devices{`,
		`ppu_devices_free{`,
		`DCGM_CUSTOM_ALLOCATE_MODE{`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q", want)
		}
	}
	if !strings.Contains(out, "} 1\n") || !strings.Contains(out, "} 7\n") {
		t.Errorf("allocation values missing:\n%s", out)
	}
}

func TestEscape(t *testing.T) {
	got := escape(`a\b"c` + "\n")
	want := `a\\b\"c\n`
	if got != want {
		t.Errorf("escape = %q, want %q", got, want)
	}
}

func TestFilterMetrics(t *testing.T) {
	out := "# HELP DCGM_FI_DEV_FB_TOTAL fb\n# TYPE DCGM_FI_DEV_FB_TOTAL gauge\nDCGM_FI_DEV_FB_TOTAL{gpu=\"0\"} 147456\n" +
		"# HELP ppu_devices_total devices\n# TYPE ppu_devices_total gauge\nppu_devices_total 8\n"
	got := filterMetrics(out, map[string]bool{"DCGM_FI_DEV_FB_TOTAL": true})
	if !strings.Contains(got, "DCGM_FI_DEV_FB_TOTAL") || strings.Contains(got, "ppu_devices_total") {
		t.Errorf("filterMetrics = %q", got)
	}
}

func TestSetWhitelist(t *testing.T) {
	path := t.TempDir() + "/metrics.csv"
	if err := os.WriteFile(path, []byte("# comment\nDCGM_FI_DEV_FB_TOTAL, gauge, help\n\nDCGM_FI_DEV_GPU_TEMP\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := New()
	if err := e.SetWhitelist(path); err != nil {
		t.Fatal(err)
	}
	if !e.whitelist["DCGM_FI_DEV_FB_TOTAL"] || !e.whitelist["DCGM_FI_DEV_GPU_TEMP"] {
		t.Errorf("whitelist = %v", e.whitelist)
	}
	if err := e.SetWhitelist(""); err != nil || e.whitelist != nil {
		t.Errorf("empty whitelist = %v, err=%v", e.whitelist, err)
	}
}
