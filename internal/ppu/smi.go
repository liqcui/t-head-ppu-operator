package ppu

import (
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SMIEntry is one row of `ppu-smi --query-ppu`.
//
// Field names are taken from ppu-smi v1.31 (`--help-query-ppu`). They are
// not the NVIDIA names: `utilization.ppu` and `temperature.ppu` are the real
// columns, and the ECC/remap/XID names differ from NVML. Using the wrong
// name makes ppu-smi reject the whole query, so discovery silently loses all
// enrichment. Keep this list in sync with the SDK's help output.
type SMIEntry struct {
	Index        int
	UUID         string
	Minor        int
	Name         string
	Architecture string
	Serial       string
	Firmware     string
	BDF          string

	MemoryTotalMiB          int
	MemoryUsedMiB           int
	MemoryFreeMiB           int
	UtilizationPct          int
	UtilizationMemoryPct    int
	TemperatureC            int
	MemoryTemperatureC      int
	PowerW                  float64
	SMClockMHz              int
	MemClockMHz             int
	AppSMClockMHz           int
	AppMemClockMHz          int
	VideoClockMHz           int
	PCIeLinkWidth           int
	PCIeLinkGen             int
	PCIeTxKBps              float64
	PCIeRxKBps              float64
	ClockThrottleReasons    int
	RetiredSBE              int
	RetiredDBE              int
	ECCUncorrectedVolatile  int
	ECCUncorrectedAggregate int
	ECCUncorrected          int // max(volatile, aggregate)
	RetiredPagesPending     bool
	RemappedRowsFailure     bool
	XIDReset                int
	XIDReboot               int
	XIDPowerCycle           int

	HasHealthColumn bool
}

// smiBaseFields is the stable minimum every ppu-smi release understands.
var smiBaseFields = []string{
	"index",
	"name",
	"architecture",
	"uuid",
	"minor_number",
	"pci.bus_id",
}

// smiMetricFields are the enrichment columns. They are appended in a second
// query only when the base query succeeds, because an unknown column in a
// combined query makes ppu-smi reject the entire request.
var smiMetricFields = []string{
	"serial",
	"vbios_version",
	"memory.total",
	"memory.used",
	"memory.free",
	"utilization.ppu",
	"utilization.memory",
	"temperature.ppu",
	"temperature.memory",
	"power.draw",
	"clocks.current.cu",
	"clocks.current.memory",
	"clocks.current.video",
	"clocks.applications.cu",
	"clocks.applications.memory",
	"pcie.link.width.current",
	"pcie.link.gen.current",
	"pcie.throughput.tx",
	"pcie.throughput.rx",
	"clocks_throttle_reasons.active",
	"retired_pages.single_bit_ecc.count",
	"retired_pages.double_bit.count",
	"ecc.errors.uncorrected.volatile.dram",
	"ecc.errors.uncorrected.aggregate.dram",
	"retired_pages.pending",
	"remapped_rows.failure",
	"xid.correctable.ppu_reset",
	"xid.correctable.os_reboot",
	"xid.correctable.cold_reboot",
}

// smiFullFields is the preferred query, in output column order.
var smiFullFields = append(append([]string{}, smiBaseFields...), smiMetricFields...)

// QuerySMI runs ppu-smi with a hard timeout and parses the CSV output.
//
// This is an optional enrichment path. The default discovery trusts /dev only,
// because ppu-smi lives in the SDK (mounted from the host) and is frequently
// broken inside containers. Callers must treat an error here as "no metrics",
// never as "no devices".
func QuerySMI(ctx context.Context, smiPath string, timeout time.Duration, ldLibraryPath string) ([]SMIEntry, error) {
	if smiPath == "" {
		return nil, fmt.Errorf("ppu: empty smi path")
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if ldLibraryPath == "" {
		ldLibraryPath = deriveLibraryPath(smiPath)
	}

	queries := [][]string{smiFullFields, smiBaseFields}
	var lastErr error
	for _, fields := range queries {
		out, err := runSMI(ctx, smiPath, timeout, ldLibraryPath, fields)
		if err != nil {
			lastErr = err
			continue
		}
		entries, err := ParseSMICSVWithFields(string(out), fields)
		if err != nil {
			lastErr = err
			continue
		}
		if len(entries) == 0 {
			lastErr = fmt.Errorf("ppu: ppu-smi returned no rows for %s", smiPath)
			continue
		}
		return entries, nil
	}
	return nil, lastErr
}

func runSMI(ctx context.Context, smiPath string, timeout time.Duration, ldLibraryPath string, fields []string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{
		"--query-ppu=" + strings.Join(fields, ","),
		"--format=csv,noheader,nounits",
	}
	cmd := exec.CommandContext(runCtx, smiPath, args...)
	if ldLibraryPath != "" {
		env := os.Environ()
		env = append(env, "LD_LIBRARY_PATH="+ldLibraryPath)
		cmd.Env = env
	}
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return out, fmt.Errorf("ppu: run %s: %w: %s", smiPath, err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return out, fmt.Errorf("ppu: run %s: %w", smiPath, err)
	}
	return out, nil
}

// deriveLibraryPath finds the SDK shared library directories relative to the
// ppu-smi binary. The real M890P SDK ships libhgml.so under
// /opt/PPU_SDK/targets/x86_64-linux/lib and the CLI under
// /opt/PPU_SDK/ppu-smi/bin, so both the tool-local lib and the target lib are
// included. Without LD_LIBRARY_PATH ppu-smi prints "libhgml.so: cannot open
// shared object file" and SMI enrichment silently degrades every card to
// Unknown.
func deriveLibraryPath(smiPath string) string {
	toolRoot := filepath.Dir(filepath.Dir(smiPath)) // .../ppu-smi
	sdkRoot := filepath.Dir(toolRoot)               // /opt/PPU_SDK
	candidates := []string{
		filepath.Join(toolRoot, "lib"),
		filepath.Join(toolRoot, "lib64"),
		filepath.Join(sdkRoot, "lib"),
		filepath.Join(sdkRoot, "lib64"),
		filepath.Join(sdkRoot, "targets", "x86_64-linux", "lib"),
		filepath.Join(sdkRoot, "targets", "x86_64-linux", "lib64"),
		filepath.Join(sdkRoot, "targets", "aarch64-linux", "lib"),
		filepath.Join(sdkRoot, "targets", "aarch64-linux", "lib64"),
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if seen[c] {
			continue
		}
		seen[c] = true
		if fi, err := os.Stat(c); err == nil && fi.IsDir() {
			out = append(out, c)
		}
	}
	return strings.Join(out, ":")
}

// ParseSMICSV parses rows using the full field set. Kept for tests and for
// callers that know the SDK supports every column.
func ParseSMICSV(raw string) ([]SMIEntry, error) {
	return ParseSMICSVWithFields(raw, smiFullFields)
}

// ParseSMICSVWithFields parses CSV rows by column name. Rows shorter than the
// base field set are skipped; missing enrichment columns simply stay zero.
func ParseSMICSVWithFields(raw string, fields []string) ([]SMIEntry, error) {
	reader := csv.NewReader(strings.NewReader(strings.TrimSpace(raw)))
	reader.FieldsPerRecord = -1
	reader.TrimLeadingSpace = true

	rows, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("ppu: parse smi csv: %w", err)
	}

	out := make([]SMIEntry, 0, len(rows))
	hasHealth := false
	for _, f := range fields {
		switch f {
		case "ecc.errors.uncorrected.volatile.dram", "ecc.errors.uncorrected.volatile.device_memory",
			"ecc.errors.uncorrected.aggregate.dram", "ecc.errors.uncorrected.aggregate.device_memory",
			"retired_pages.pending", "remapped_rows.failure",
			"xid.correctable.ppu_reset", "xid.correctable.os_reboot", "xid.correctable.cold_reboot":
			hasHealth = true
		}
	}
	for _, row := range rows {
		if len(row) < len(smiBaseFields) {
			continue
		}
		e := SMIEntry{HasHealthColumn: hasHealth}
		for i, field := range fields {
			if i >= len(row) {
				break
			}
			v := strings.TrimSpace(row[i])
			switch field {
			case "index":
				e.Index = atoiDefault(v)
			case "name", "ppu_name":
				e.Name = v
			case "architecture":
				e.Architecture = v
			case "uuid", "ppu_uuid":
				e.UUID = v
			case "minor_number":
				e.Minor = atoiDefault(v)
			case "pci.bus_id", "ppu_bus_id":
				e.BDF = normalizeBDF(v)
			case "serial", "ppu_serial":
				e.Serial = v
			case "vbios_version":
				e.Firmware = v
			case "memory.total":
				e.MemoryTotalMiB = atoiDefault(v)
			case "memory.used":
				e.MemoryUsedMiB = atoiDefault(v)
			case "memory.free":
				e.MemoryFreeMiB = atoiDefault(v)
			case "utilization.ppu":
				e.UtilizationPct = atoiDefault(v)
			case "utilization.memory":
				e.UtilizationMemoryPct = atoiDefault(v)
			case "temperature.ppu":
				e.TemperatureC = atoiDefault(v)
			case "temperature.memory":
				e.MemoryTemperatureC = atoiDefault(v)
			case "power.draw":
				e.PowerW = floatDefault(v)
			case "clocks.current.cu", "clocks.cu":
				e.SMClockMHz = atoiDefault(v)
			case "clocks.current.memory", "clocks.mem":
				e.MemClockMHz = atoiDefault(v)
			case "clocks.current.video", "clocks.video":
				e.VideoClockMHz = atoiDefault(v)
			case "clocks.applications.cu":
				e.AppSMClockMHz = atoiDefault(v)
			case "clocks.applications.memory", "clocks.applications.mem":
				e.AppMemClockMHz = atoiDefault(v)
			case "pcie.link.width.current":
				e.PCIeLinkWidth = atoiDefault(v)
			case "pcie.link.gen.current":
				e.PCIeLinkGen = atoiDefault(v)
			case "pcie.throughput.tx":
				e.PCIeTxKBps = floatDefault(v)
			case "pcie.throughput.rx":
				e.PCIeRxKBps = floatDefault(v)
			case "clocks_throttle_reasons.active":
				e.ClockThrottleReasons = atoiDefault(v)
			case "retired_pages.single_bit_ecc.count", "retired_pages.sbe":
				e.RetiredSBE = atoiDefault(v)
			case "retired_pages.double_bit.count", "retired_pages.dbe":
				e.RetiredDBE = atoiDefault(v)
			case "ecc.errors.uncorrected.volatile.dram", "ecc.errors.uncorrected.volatile.device_memory":
				e.ECCUncorrectedVolatile = atoiDefault(v)
			case "ecc.errors.uncorrected.aggregate.dram", "ecc.errors.uncorrected.aggregate.device_memory":
				e.ECCUncorrectedAggregate = atoiDefault(v)
			case "retired_pages.pending":
				e.RetiredPagesPending = boolDefault(v)
			case "remapped_rows.failure":
				e.RemappedRowsFailure = boolDefault(v)
			case "xid.correctable.ppu_reset":
				e.XIDReset = atoiDefault(v)
			case "xid.correctable.os_reboot":
				e.XIDReboot = atoiDefault(v)
			case "xid.correctable.cold_reboot":
				e.XIDPowerCycle = atoiDefault(v)
			}
		}
		e.ECCUncorrected = e.ECCUncorrectedVolatile
		if e.ECCUncorrectedAggregate > e.ECCUncorrected {
			e.ECCUncorrected = e.ECCUncorrectedAggregate
		}
		out = append(out, e)
	}
	return out, nil
}

// atoiDefault tolerates "[N/A]", "N/A", "", "No"/"Yes" and whitespace, all of
// which the SDK emits for unsupported columns.
func atoiDefault(s string) int {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "[]")
	if s == "" || strings.EqualFold(s, "N/A") || strings.EqualFold(s, "not supported") {
		return 0
	}
	// Values may carry a unit suffix when nounits is not honoured.
	if i := strings.IndexAny(s, " "); i > 0 {
		s = s[:i]
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// floatDefault is atoiDefault for power/throughput columns that may be
// fractional ("218.10 W").
func floatDefault(s string) float64 {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "[]")
	if s == "" || strings.EqualFold(s, "N/A") || strings.EqualFold(s, "not supported") {
		return 0
	}
	if i := strings.IndexAny(s, " "); i > 0 {
		s = s[:i]
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

// boolDefault maps ppu-smi booleans to Go bools. "Failure"/"failed" are
// treated as true because the column name is remapped_rows.failure.
func boolDefault(s string) bool {
	switch strings.ToLower(strings.TrimSpace(strings.Trim(s, "[]"))) {
	case "yes", "true", "enabled", "failure", "failed", "1":
		return true
	default:
		return false
	}
}
