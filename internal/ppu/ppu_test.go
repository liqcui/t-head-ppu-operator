package ppu

import (
	"os"
	"path/filepath"
	"testing"
)

// These tests cover the parsing layers only. The rdev verification path needs
// real character devices and is exercised on hardware, not here.

func TestReadProcTolerantParsing(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "driver", "alixpu", "ppus", "ppu0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := `UUID: 0000:3b:00.0
Device Minor: 0
Device Major: 507
Model: M890P
Memory Total: 65536 MiB
`
	if err := os.WriteFile(filepath.Join(dir, "information"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	// A second card with an unexpected key casing and no major: must still parse.
	dir2 := filepath.Join(root, "driver", "alixpu", "ppus", "ppu1")
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatal(err)
	}
	content2 := "uuid: GPU-abc-123\nDEVICE MINOR: 1\n"
	if err := os.WriteFile(filepath.Join(dir2, "information"), []byte(content2), 0o644); err != nil {
		t.Fatal(err)
	}

	entries, err := ReadProc(root)
	if err != nil {
		t.Fatalf("ReadProc: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if entries[0].Minor != 0 || entries[0].Major != 507 {
		t.Errorf("entry0 major/minor = %d/%d, want 507/0", entries[0].Major, entries[0].Minor)
	}
	if entries[0].BDF != "0000:3b:00.0" {
		t.Errorf("entry0 BDF = %q", entries[0].BDF)
	}
	if entries[1].Major != -1 {
		t.Errorf("entry1 major = %d, want -1 (absent)", entries[1].Major)
	}
	if entries[1].UUID != "GPU-abc-123" {
		t.Errorf("entry1 UUID = %q", entries[1].UUID)
	}
}

func TestReadProcMissingDirIsNotFatal(t *testing.T) {
	entries, err := ReadProc(t.TempDir())
	if err == nil {
		t.Fatal("expected an error for a missing procfs tree")
	}
	if entries != nil {
		t.Fatalf("expected nil entries, got %v", entries)
	}
}

func TestScanPCI(t *testing.T) {
	root := t.TempDir()
	mk := func(bdf, vendor, device, class, numa string) {
		dir := filepath.Join(root, "bus", "pci", "devices", bdf)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, val := range map[string]string{"vendor": vendor, "device": device, "class": class, "numa_node": numa} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(val+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("0000:3b:00.0", "0x1ded", "0x6005", "0x030200", "0")
	mk("0000:3b:00.1", "0x1ded", "0x6005", "0x030200", "1")
	mk("0000:5c:00.0", "0x10de", "0x0000", "0x030000", "0") // must be ignored (different vendor)
	mk("0000:55:00.0", "0x1ded", "0x3050", "0x010802", "0") // must be ignored (NVMe, same vendor)

	devices, err := ScanPCI(root)
	if err != nil {
		t.Fatalf("ScanPCI: %v", err)
	}
	if len(devices) != 2 {
		t.Fatalf("got %d devices, want 2", len(devices))
	}
	if devices[0].BDF != "0000:3b:00.0" || devices[0].NUMANode != 0 {
		t.Errorf("device0 = %+v", devices[0])
	}
	if devices[1].NUMANode != 1 {
		t.Errorf("device1 numa = %d, want 1", devices[1].NUMANode)
	}
}

func TestParseSMICSV(t *testing.T) {
	fields := []string{
		"index", "uuid", "minor_number", "pci.bus_id",
		"memory.total", "memory.used", "memory.free",
		"utilization.ppu", "utilization.memory",
		"temperature.ppu", "power.draw",
		"clocks.current.cu", "clocks.current.memory", "clocks.current.video",
		"clocks.applications.cu", "clocks.applications.memory",
		"pcie.link.width.current", "pcie.link.gen.current",
		"pcie.throughput.tx", "pcie.throughput.rx",
		"clocks_throttle_reasons.active",
		"retired_pages.single_bit_ecc.count", "retired_pages.double_bit.count",
		"ecc.errors.uncorrected.volatile.dram", "ecc.errors.uncorrected.aggregate.dram",
		"retired_pages.pending", "remapped_rows.failure",
		"xid.correctable.ppu_reset", "xid.correctable.os_reboot", "xid.correctable.cold_reboot",
	}
	raw := "0, GPU-aaa, 1, 00000000:ED:00.0, 147456, 1024, 146432, 37, 12, 41, 218.10, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, No, No, [N/A], [N/A], [N/A]\n" +
		"1, GPU-bbb, 2, 00000000:EF:00.0, 147456, 2048, 145408, 55, 20, 102, 210.5, 1300, 1600, 925, 1300, 1600, 16, 5, 100.5, 200.5, 0, 0, 0, 3, 3, No, No, 1, 0, 0\n" +
		"2, GPU-ccc, 3, 00000000:B9:00.0, 147456, 0, 147456, 0, 0, 39, 0, 1300, 1600, 925, 1300, 1600, 16, 5, 0, 0, 0, 0, 0, [N/A], [N/A], Yes, No, [N/A], [N/A], [N/A]\n"

	entries, err := ParseSMICSVWithFields(raw, fields)
	if err != nil {
		t.Fatalf("ParseSMICSV: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3", len(entries))
	}
	if entries[1].ECCUncorrected != 3 {
		t.Errorf("entry1 ecc = %d, want 3", entries[1].ECCUncorrected)
	}
	if entries[1].TemperatureC != 102 {
		t.Errorf("entry1 temp = %d, want 102", entries[1].TemperatureC)
	}
	if entries[1].BDF != "0000:ef:00.0" {
		t.Errorf("entry1 bdf = %q", entries[1].BDF)
	}
	if entries[1].AppSMClockMHz != 1300 || entries[1].AppMemClockMHz != 1600 || entries[1].VideoClockMHz != 925 {
		t.Errorf("entry1 app/video clocks = %d/%d/%d", entries[1].AppSMClockMHz, entries[1].AppMemClockMHz, entries[1].VideoClockMHz)
	}
	if entries[1].PCIeLinkWidth != 16 || entries[1].PCIeLinkGen != 5 {
		t.Errorf("entry1 pcie = gen%d width%d", entries[1].PCIeLinkGen, entries[1].PCIeLinkWidth)
	}
	if entries[1].PCIeTxKBps != 100.5 || entries[1].PCIeRxKBps != 200.5 {
		t.Errorf("entry1 pcie throughput = %v/%v", entries[1].PCIeTxKBps, entries[1].PCIeRxKBps)
	}
	if entries[1].RetiredSBE != 0 || entries[1].RetiredDBE != 0 {
		t.Errorf("entry1 retired = %d/%d", entries[1].RetiredSBE, entries[1].RetiredDBE)
	}
	if entries[2].ECCUncorrected != 0 {
		t.Errorf("entry2 ecc = %d, want 0 for [N/A]", entries[2].ECCUncorrected)
	}
	if !entries[2].RetiredPagesPending {
		t.Errorf("entry2 retired pages pending = false, want true")
	}
	if !entries[1].HasHealthColumn {
		t.Errorf("entry1 HasHealthColumn = false, want true")
	}
}

func TestEnrichFromSMIHealthGrading(t *testing.T) {
	devices := []Device{
		{UUID: "GPU-aaa", BDF: "0000:3b:00.0", Minor: 0, Health: HealthHealthy},
		{UUID: "GPU-bbb", BDF: "0000:3b:00.1", Minor: 1, Health: HealthHealthy},
		{UUID: "GPU-ccc", BDF: "0000:3c:00.0", Minor: 2, Health: HealthHealthy},
	}
	smi := []SMIEntry{
		{UUID: "GPU-aaa", Minor: 0, Name: "M890P", TemperatureC: 40},
		{UUID: "GPU-bbb", Minor: 1, Name: "M890P", TemperatureC: 60, ECCUncorrected: 2, ECCUncorrectedVolatile: 2},
		{UUID: "GPU-ccc", Minor: 2, Name: "M890P", TemperatureC: 99},
	}
	enrichFromSMI(devices, smi)

	if devices[0].Health != HealthHealthy {
		t.Errorf("dev0 health = %s, want Healthy", devices[0].Health)
	}
	if devices[1].Health != HealthUnhealthy {
		t.Errorf("dev1 health = %s, want Unhealthy", devices[1].Health)
	}
	if devices[2].Health != HealthDegraded {
		t.Errorf("dev2 health = %s, want Degraded", devices[2].Health)
	}
}

func TestHealthAllocatable(t *testing.T) {
	cases := map[Health]bool{
		HealthHealthy:   true,
		HealthDegraded:  true,
		HealthUnhealthy: false,
		HealthUnknown:   false,
	}
	for h, want := range cases {
		if got := h.Allocatable(); got != want {
			t.Errorf("Health(%s).Allocatable() = %v, want %v", h, got, want)
		}
	}
}
