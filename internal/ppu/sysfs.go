package ppu

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// readFileTrim reads a sysfs attribute and trims whitespace. sysfs attributes
// conventionally end with a newline and some drivers pad with spaces.
func readFileTrim(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// ScanPCI walks <sysRoot>/bus/pci/devices and returns every function whose
// vendor ID matches PCIVendorID.
//
// Class is reported but NOT used as a filter: the PPU class is outside NFD's
// default whitelist and some SKUs report a generic class during early boot.
// Filtering on class here would silently lose cards, which is the exact
// failure mode this package exists to prevent.
func ScanPCI(sysRoot string) ([]PCIDevice, error) {
	base := filepath.Join(sysRoot, "bus", "pci", "devices")
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}

	out := make([]PCIDevice, 0, len(entries))
	for _, e := range entries {
		dir := filepath.Join(base, e.Name())
		vendor, err := readFileTrim(filepath.Join(dir, "vendor"))
		if err != nil {
			continue
		}
		if normalizePCIID(vendor) != normalizePCIID(PCIVendorID) {
			continue
		}

		dev := PCIDevice{
			BDF:      e.Name(),
			Vendor:   vendor,
			NUMANode: -1,
		}
		dev.Device, _ = readFileTrim(filepath.Join(dir, "device"))
		dev.Class, _ = readFileTrim(filepath.Join(dir, "class"))

		if numa, err := readFileTrim(filepath.Join(dir, "numa_node")); err == nil {
			if n, err := strconv.Atoi(numa); err == nil {
				dev.NUMANode = n
			}
		}

		// driver is a symlink to the bound driver directory; absent means the
		// device is unbound (e.g. prepared for vfio).
		if target, err := os.Readlink(filepath.Join(dir, "driver")); err == nil {
			dev.Driver = filepath.Base(target)
		}

		out = append(out, dev)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].BDF < out[j].BDF })
	return out, nil
}

// normalizePCIID lowercases and strips the 0x prefix so that sysfs ("0x1ded"),
// constants ("0x1ded") and user input ("1ded", "1DED") compare equal.
func normalizePCIID(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.TrimPrefix(s, "0x")
}

// ReadModuleVersions reads /sys/module/<name>/version for the modules we
// require. Missing modules are returned with an empty version so the caller can
// distinguish "present but no version attribute" from "absent".
func ReadModuleVersions(sysRoot string) map[string]string {
	out := map[string]string{}
	for _, m := range []string{ModulePCI, ModuleXPU, ModulePeerMem} {
		v, err := readFileTrim(filepath.Join(sysRoot, "module", m, "version"))
		if err != nil {
			out[m] = ""
			continue
		}
		out[m] = v
	}
	return out
}

// ModuleLoaded reports whether /sys/module/<name> exists. This is a stronger
// signal than the version attribute, which older builds omit.
func ModuleLoaded(sysRoot, name string) bool {
	_, err := os.Stat(filepath.Join(sysRoot, "module", name))
	return err == nil
}

// ReadFacts loads the provisioning-image facts file. A missing or malformed
// file is not an error: it only means no static overrides are available.
func ReadFacts(path string) NodeFacts {
	var f NodeFacts
	if path == "" {
		return f
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return f
	}
	// Hand-rolled instead of encoding/json so that an unknown key or a comment
	// does not discard the whole file. The format is flat by contract.
	s := strings.TrimSpace(string(b))
	s = strings.TrimPrefix(s, "{")
	s = strings.TrimSuffix(s, "}")
	for _, part := range strings.Split(s, ",") {
		kv := strings.SplitN(part, ":", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.Trim(strings.TrimSpace(kv[0]), `"`)
		val := strings.Trim(strings.TrimSpace(kv[1]), `"`)
		switch key {
		case "product":
			f.Product = val
		case "family":
			f.Family = val
		case "memory":
			f.Memory = val
		case "driver":
			f.Driver = val
		}
	}
	return f
}
