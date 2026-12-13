package topology

import (
	"testing"
	"time"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

func TestBuildGroupsByNUMA(t *testing.T) {
	inv := &ppu.Inventory{Devices: []ppu.Device{
		{Index: 0, UUID: "GPU-0", BDF: "0000:4d:00.0", NUMA: 0, Health: ppu.HealthHealthy},
		{Index: 1, UUID: "GPU-1", BDF: "0000:4f:00.0", NUMA: 0, Health: ppu.HealthHealthy},
		{Index: 2, UUID: "GPU-2", BDF: "0000:81:00.0", NUMA: 2, Health: ppu.HealthHealthy},
	}}
	r := Build(inv)
	if len(r.NUMAGroups) != 2 {
		t.Fatalf("groups = %d, want 2", len(r.NUMAGroups))
	}
	if r.NUMAGroups[0].NUMA != 0 || len(r.NUMAGroups[0].DeviceIDs) != 2 {
		t.Errorf("group0 = %+v", r.NUMAGroups[0])
	}
	if r.NUMAGroups[1].NUMA != 2 {
		t.Errorf("group1 = %+v", r.NUMAGroups[1])
	}
}

func TestSameGroupingIgnoresTimestamp(t *testing.T) {
	a := Report{Version: 1, GeneratedAt: time.Now(), NUMAGroups: []NUMAGroup{{NUMA: 0}}}
	b := Report{Version: 1, GeneratedAt: time.Now().Add(time.Hour), NUMAGroups: []NUMAGroup{{NUMA: 0}}}
	if !sameGrouping(a, b) {
		t.Error("sameGrouping should ignore GeneratedAt")
	}
	b.NUMAGroups[0].NUMA = 1
	if sameGrouping(a, b) {
		t.Error("sameGrouping should detect grouping changes")
	}
}
