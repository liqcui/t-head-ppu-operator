package ppu

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ProcEntry is one entry under /proc/driver/alixpu/ppus/<id>/information.
type ProcEntry struct {
	DirName string
	UUID    string
	BDF     string
	Model   string
	Major   int
	Minor   int
}

// ReadProc parses /proc/driver/alixpu/ppus.
//
// The file format is key: value per line and is not covered by a stable ABI.
// Parsing is therefore deliberately lenient: keys are matched case
// insensitively, unknown keys are ignored, and a missing "Device Minor" makes
// the entry unusable (we would have no way to verify the /dev mapping) but does
// not abort the whole scan.
func ReadProc(procRoot string) ([]ProcEntry, error) {
	base := filepath.Join(procRoot, "driver", "alixpu", "ppus")
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}

	out := make([]ProcEntry, 0, len(entries))
	for _, e := range entries {
		infoPath := filepath.Join(base, e.Name(), "information")
		raw, err := os.ReadFile(infoPath)
		if err != nil {
			continue
		}

		pe := ProcEntry{DirName: e.Name(), Major: -1, Minor: -1}
		for _, line := range strings.Split(string(raw), "\n") {
			kv := strings.SplitN(line, ":", 2)
			if len(kv) != 2 {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(kv[0]))
			val := strings.TrimSpace(kv[1])

			switch key {
			case "uuid", "ppu uuid":
				pe.UUID = val
			case "pci bus id", "pci bdf", "bus id", "bdf", "bus location":
				pe.BDF = normalizeBDF(val)
			case "device major":
				if n, err := strconv.Atoi(firstField(val)); err == nil {
					pe.Major = n
				}
			case "device minor":
				if n, err := strconv.Atoi(firstField(val)); err == nil {
					pe.Minor = n
				}
			case "model", "product", "board type":
				if pe.Model == "" {
					pe.Model = val
				}
			}
		}

		if pe.Minor < 0 {
			continue
		}
		if pe.BDF == "" && looksLikeBDF(pe.UUID) {
			// Some SDK builds put the BDF in the UUID field when no real UUID
			// is available. Treating it as a BDF still gives us NUMA mapping.
			pe.BDF = normalizeBDF(pe.UUID)
		}
		out = append(out, pe)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Minor < out[j].Minor })
	return out, nil
}

func firstField(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

func looksLikeBDF(s string) bool {
	// 0000:3b:00.0 -> 4-8-2-1 hex groups. Cheap check is enough here.
	return len(s) >= 12 && strings.Count(s, ":") == 2 && strings.Contains(s, ".")
}

func normalizeBDF(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	parts := strings.Split(s, ":")
	// Accept "3b:00.0" (no domain) and "00000000:ed:00.0" (32-bit domain as
	// printed by ppu-smi). sysfs uses a 4-hex domain, so normalize to that.
	if len(parts) == 2 {
		parts = append([]string{"0000"}, parts...)
	}
	if len(parts) != 3 {
		return s
	}
	domain := strings.TrimLeft(parts[0], "0")
	if domain == "" {
		domain = "0"
	}
	if len(domain) > 4 {
		domain = domain[len(domain)-4:]
	}
	parts[0] = strings.Repeat("0", 4-len(domain)) + domain
	// bus and device are fixed-width in the canonical form.
	if len(parts[1]) == 1 {
		parts[1] = "0" + parts[1]
	}
	// device.function: pad the device part, keep the function.
	df := strings.SplitN(parts[2], ".", 2)
	if len(df) == 2 {
		if len(df[0]) == 1 {
			df[0] = "0" + df[0]
		}
		parts[2] = df[0] + "." + df[1]
	}
	return strings.Join(parts, ":")
}
