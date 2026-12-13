package ppu

import (
	"context"
	"encoding/csv"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// SMIEntry is one row of `ppu-smi --query-ppu`.
//
// Every field is nullable: the CSV column set changes between SAIL SDK
// releases, and a missing column must degrade the metric, not fail discovery.
type SMIEntry struct {
	Index           int
	UUID            string
	Minor           int
	Name            string
	MemoryTotalMiB  int
	MemoryUsedMiB   int
	UtilizationPct  int
	TemperatureC    int
	ECCUncorrected  int
	RemappedRows    int
	XIDReset        int
	XIDReboot       int
	XIDPowerCycle   int
	HasHealthColumn bool
}

// queryFields is the column order we request. Keeping it as a slice (not a
// string literal) lets the parser map by position while staying readable.
var queryFields = []string{
	"index",
	"uuid",
	"minor_number",
	"name",
	"memory.total",
	"memory.used",
	"utilization.ppu",
	"temperature.ppu",
	"ecc.volatile.uncorrected.aggregate.total",
	"retired_pages.pending",
	"xid.errors.reset",
	"xid.errors.reboot",
	"xid.errors.power_cycle",
}

// QuerySMI runs ppu-smi with a hard timeout and parses the CSV output.
//
// This is an optional enrichment path. The default discovery trusts /dev only,
// because ppu-smi lives in the SDK (mounted from the host) and is frequently
// broken inside containers. Callers must treat an error here as "no metrics",
// never as "no devices".
func QuerySMI(ctx context.Context, smiPath string, timeout time.Duration) ([]SMIEntry, error) {
	if smiPath == "" {
		return nil, fmt.Errorf("ppu: empty smi path")
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{"--query-ppu=" + strings.Join(queryFields, ","), "--format=csv,noheader,nounits"}
	cmd := exec.CommandContext(ctx, smiPath, args...)
	// The SDK's shared libraries are frequently resolvable only from the host
	// mount, so do not rewrite the environment here.
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ppu: run %s: %w", smiPath, err)
	}
	return ParseSMICSV(string(out))
}

// ParseSMICSV parses rows of "8, GPU-xxxx, 0, M890P, 65536, ..." into entries.
// Rows with fewer fields than the minimum are skipped rather than guessed.
func ParseSMICSV(raw string) ([]SMIEntry, error) {
	reader := csv.NewReader(strings.NewReader(strings.TrimSpace(raw)))
	reader.FieldsPerRecord = -1
	reader.TrimLeadingSpace = true

	rows, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("ppu: parse smi csv: %w", err)
	}

	out := make([]SMIEntry, 0, len(rows))
	for _, row := range rows {
		if len(row) < 4 {
			continue
		}
		e := SMIEntry{
			Index: atoiDefault(row[0]),
			UUID:  strings.TrimSpace(row[1]),
			Minor: atoiDefault(row[2]),
			Name:  strings.TrimSpace(row[3]),
		}
		if len(row) > 4 {
			e.MemoryTotalMiB = atoiDefault(row[4])
		}
		if len(row) > 5 {
			e.MemoryUsedMiB = atoiDefault(row[5])
		}
		if len(row) > 6 {
			e.UtilizationPct = atoiDefault(row[6])
		}
		if len(row) > 7 {
			e.TemperatureC = atoiDefault(row[7])
		}
		if len(row) > 8 {
			e.ECCUncorrected = atoiDefault(row[8])
		}
		if len(row) > 9 {
			e.RemappedRows = atoiDefault(row[9])
		}
		if len(row) > 10 {
			e.XIDReset = atoiDefault(row[10])
		}
		if len(row) > 11 {
			e.XIDReboot = atoiDefault(row[11])
		}
		if len(row) > 12 {
			e.XIDPowerCycle = atoiDefault(row[12])
		}
		e.HasHealthColumn = len(row) > 8
		out = append(out, e)
	}
	return out, nil
}

// atoiDefault tolerates "[N/A]", "N/A", "" and whitespace, all of which the
// SDK emits for unsupported columns.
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
