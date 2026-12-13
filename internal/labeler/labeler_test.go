package labeler

import (
	"testing"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

func TestComputeRealM890P(t *testing.T) {
	inv := &ppu.Inventory{
		Devices: []ppu.Device{
			{UUID: "GPU-1", Model: "ZW-M890P", MemoryMiB: 147456, BoundDriver: "alipci", Health: ppu.HealthHealthy},
			{UUID: "GPU-2", Model: "ZW-M890P", MemoryMiB: 147456, BoundDriver: "alipci", Health: ppu.HealthHealthy},
		},
	}
	l := Compute(inv, ppu.NodeFacts{}, "ppu.alibabacloud.com/")

	cases := map[string]string{
		"ppu.alibabacloud.com/gpu.installed": "true",
		"ppu.alibabacloud.com/gpu.count":     "2",
		"ppu.alibabacloud.com/gpu.product":   "M890P",
		"ppu.alibabacloud.com/gpu.family":    "gpgpu2",
		"ppu.alibabacloud.com/gpu.memory":    "144GiB",
		"ppu.alibabacloud.com/gpu.mode":      "passthrough",
		"ppu.alibabacloud.com/vendor":        "t-head",
	}
	for k, want := range cases {
		if got := l[k]; got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestComputeNoDevices(t *testing.T) {
	l := Compute(&ppu.Inventory{}, ppu.NodeFacts{}, "")
	if l["ppu.alibabacloud.com/gpu.installed"] != "false" {
		t.Errorf("installed = %q, want false", l["ppu.alibabacloud.com/gpu.installed"])
	}
	if l["ppu.alibabacloud.com/gpu.count"] != "0" {
		t.Errorf("count = %q, want 0", l["ppu.alibabacloud.com/gpu.count"])
	}
	if l["ppu.alibabacloud.com/gpu.mode"] != "none" {
		t.Errorf("mode = %q, want none", l["ppu.alibabacloud.com/gpu.mode"])
	}
}

func TestComputeFactsWin(t *testing.T) {
	inv := &ppu.Inventory{Devices: []ppu.Device{{Model: "ZW-M890P", BoundDriver: "vfio-pci", Health: ppu.HealthHealthy}}}
	l := Compute(inv, ppu.NodeFacts{Product: "810E", Family: "ppu001", Memory: "96GB"}, "ppu.alibabacloud.com/")
	if l["ppu.alibabacloud.com/gpu.product"] != "810E" {
		t.Errorf("product = %q", l["ppu.alibabacloud.com/gpu.product"])
	}
	if l["ppu.alibabacloud.com/gpu.family"] != "ppu001" {
		t.Errorf("family = %q", l["ppu.alibabacloud.com/gpu.family"])
	}
	if l["ppu.alibabacloud.com/gpu.memory"] != "96GB" {
		t.Errorf("memory = %q", l["ppu.alibabacloud.com/gpu.memory"])
	}
	if l["ppu.alibabacloud.com/gpu.mode"] != "vfio" {
		t.Errorf("mode = %q", l["ppu.alibabacloud.com/gpu.mode"])
	}
}
