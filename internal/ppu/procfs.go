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
			case "uuid":
				pe.UUID = val
			case "pci bus id", "pci bdf", "bus id", "bdf":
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
	// Strip a trailing domain if the driver reports 3b:00.0 only.
	if len(s) > 0 && strings.Count(s, ":") == 1 {
		s = "0000:" + s
	}
	return s
}
