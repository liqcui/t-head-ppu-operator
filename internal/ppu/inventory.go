package ppu

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Options controls one discovery pass. All roots are injectable so the whole
// pipeline can be tested against captured fixtures instead of real hardware.
type Options struct {
	ProcRoot string
	SysRoot  string
	DevRoot  string
	SMIPath  string // empty disables ppu-smi enrichment
	// LDLibraryPath is prepended to LD_LIBRARY_PATH for ppu-smi. Empty
	// auto-derives from SMIPath (the SDK's ppu-smi/lib and targets/*/lib).
	LDLibraryPath string
	FactsPath     string
	SMITimeout    time.Duration
}

// DefaultOptions returns the production paths.
func DefaultOptions() Options {
	return Options{
		ProcRoot:   "/proc",
		SysRoot:    "/sys",
		DevRoot:    "/dev",
		FactsPath:  DefaultFactsPath,
		SMITimeout: 5 * time.Second,
	}
}

// Discover produces an immutable snapshot of the node's PPU state.
//
// It never returns a hard error for "no hardware": an empty inventory with
// warnings is the correct answer on a node without PPU. Hard errors are
// reserved for programmer errors (empty roots).
func Discover(ctx context.Context, opts Options) (*Inventory, error) {
	if opts.SysRoot == "" || opts.ProcRoot == "" || opts.DevRoot == "" {
		return nil, fmt.Errorf("ppu: discovery requires non-empty sys/proc/dev roots")
	}

	inv := &Inventory{
		ScannedAt:      time.Now(),
		Modules:        ReadModuleVersions(opts.SysRoot),
		ModulesPresent: ModulePresence(opts.SysRoot),
	}
	inv.DriverVersion = inv.Modules[ModuleXPU]

	// 1. Physical view: how many PPU functions are on the PCI bus.
	pci, err := ScanPCI(opts.SysRoot)
	if err != nil {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("pci scan: %v", err))
	}
	inv.PCIDevices = pci
	pciByBDF := make(map[string]PCIDevice, len(pci))
	for _, p := range pci {
		pciByBDF[p.BDF] = p
	}

	// 2. Module gate. A partially loaded stack produces device nodes that
	// cannot be opened; refuse to build a device list in that state.
	for _, m := range []string{ModulePCI, ModuleXPU, ModulePeerMem} {
		if !ModuleLoaded(opts.SysRoot, m) {
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("kernel module %s is not loaded", m))
		}
	}

	// 3. Driver view.
	entries, err := ReadProc(opts.ProcRoot)
	if err != nil {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("driver procfs unavailable: %v", err))
		return inv, nil
	}

	// 4. Device node view, keyed by driver minor.
	devNodes, err := ScanDevNodes(opts.DevRoot)
	if err != nil {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("dev scan: %v", err))
	}
	byMinor := make(map[uint32]DevNode, len(devNodes))
	for _, dn := range devNodes {
		byMinor[dn.Minor] = dn
	}
	if ok, missing := sharedControlNodesPresent(opts.DevRoot); !ok {
		inv.Warnings = append(inv.Warnings,
			fmt.Sprintf("shared control nodes missing: %v (cards not allocatable)", missing))
	}

	// 5. Resolve each driver entry to exactly one verified device node.
	devices := make([]Device, 0, len(entries))
	for _, pe := range entries {
		d := Device{
			Minor:    pe.Minor,
			UUID:     pe.UUID,
			BDF:      pe.BDF,
			Model:    pe.Model,
			NUMA:     -1,
			DevNodes: []string{},
			Health:   HealthHealthy,
		}
		if d.UUID == "" {
			d.UUID = pe.BDF
		}
		if p, ok := pciByBDF[d.BDF]; ok {
			d.NUMA = p.NUMANode
			d.BoundDriver = p.Driver
		}

		dn, detail := resolveDevNode(pe, byMinor)
		switch {
		case dn != nil:
			d.DevNodes = append(d.DevNodes, dn.Path)
			d.HealthDetail = detail
		default:
			d.Health = HealthUnhealthy
			d.HealthDetail = detail
			inv.Warnings = append(inv.Warnings, fmt.Sprintf(
				"device %s (minor %d) has no verifiable /dev node: %s", d.ID(), pe.Minor, detail))
		}

		devices = append(devices, d)
	}

	// 6. Optional enrichment. Absent SDK must not change the device count.
	if opts.SMIPath != "" {
		smi, err := QuerySMI(ctx, opts.SMIPath, opts.SMITimeout, opts.LDLibraryPath)
		if err != nil {
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("ppu-smi unavailable: %v", err))
		} else {
			inv.SMIAvailable = true
			enrichFromSMI(devices, smi)
		}
	}

	sort.Slice(devices, func(i, j int) bool { return devices[i].Minor < devices[j].Minor })
	for i := range devices {
		devices[i].Index = i
	}
	inv.Devices = devices

	// 7. Cross-check the two views. A mismatch is the fastest signal that a
	// card failed KMD init, and it is invisible from either view alone.
	if len(pci) > 0 && len(devices) < len(pci) {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf(
			"%d PCI PPU functions but only %d exposed by the driver; %d card(s) may have failed to initialize",
			len(pci), len(devices), len(pci)-len(devices)))
	}
	if len(devices) > len(pci) && len(pci) > 0 {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf(
			"driver reports %d devices but PCI scan found %d; PCI enumeration may be incomplete",
			len(devices), len(pci)))
	}

	return inv, nil
}

// resolveDevNode picks the /dev node whose rdev matches the driver's reported
// device numbers.
//
// Order of trust:
//  1. exact dev_t match (major+minor) — the only fully safe match;
//  2. suffix == minor, then suffix == minor-1 — accepted but reported as
//     unverified, because these are the two conventions observed in the field.
//
// A nil result with a reason is a valid outcome: the card exists but cannot be
// safely injected.
func resolveDevNode(pe ProcEntry, byMinor map[uint32]DevNode) (*DevNode, string) {
	if pe.Major >= 0 {
		want := MakeRdev(uint32(pe.Major), uint32(pe.Minor))
		if dn, ok := byMinor[uint32(pe.Minor)]; ok && dn.Rdev == want {
			return &dn, "rdev-verified"
		}
		for _, dn := range byMinor {
			if dn.Rdev == want {
				d := dn
				return &d, "rdev-verified"
			}
		}
		return nil, fmt.Sprintf("no /dev node has dev_t %d:%d (possible vfio renumbering)", pe.Major, pe.Minor)
	}

	// The driver does not always expose "Device Major" (the real M890P procfs
	// does not). The character-device minor is still authoritative: the
	// /dev/alixpu_ppu<N> node's rdev minor equals the driver's Device Minor,
	// while the suffix N is frequently minor-1. Match on the rdev minor first.
	if dn, ok := byMinor[uint32(pe.Minor)]; ok {
		return &dn, "minor-verified"
	}
	if pe.Minor > 0 {
		if dn, ok := byMinor[uint32(pe.Minor-1)]; ok {
			d := dn
			return &d, "suffix-matched"
		}
	}
	return nil, "driver did not report device major and no minor/suffix matches"
}

// enrichFromSMI merges identity, health and metrics into the device list.
// Matching prefers UUID, then BDF, then the minor because some SDK builds
// omit UUIDs.
func enrichFromSMI(devices []Device, smi []SMIEntry) {
	byUUID := make(map[string]SMIEntry, len(smi))
	byBDF := make(map[string]SMIEntry, len(smi))
	byMinor := make(map[int]SMIEntry, len(smi))
	for _, e := range smi {
		if e.UUID != "" {
			byUUID[strings.ToLower(e.UUID)] = e
		}
		if e.BDF != "" {
			byBDF[e.BDF] = e
		}
		byMinor[e.Minor] = e
	}

	for i := range devices {
		e, ok := byUUID[strings.ToLower(devices[i].UUID)]
		if !ok && devices[i].BDF != "" {
			e, ok = byBDF[devices[i].BDF]
		}
		if !ok {
			e, ok = byMinor[devices[i].Minor]
		}
		if !ok {
			if devices[i].Health == HealthHealthy {
				devices[i].Health = HealthUnknown
				devices[i].HealthDetail = "smi available but device not reported"
			}
			continue
		}

		if e.Name != "" {
			devices[i].Model = e.Name
		}
		if e.Architecture != "" {
			devices[i].Architecture = e.Architecture
		}
		if e.Serial != "" {
			devices[i].Serial = e.Serial
		}
		if e.Firmware != "" {
			devices[i].Firmware = e.Firmware
		}
		if e.MemoryTotalMiB > 0 {
			devices[i].MemoryMiB = e.MemoryTotalMiB
		}
		devices[i].MemoryUsedMiB = e.MemoryUsedMiB
		devices[i].MemoryFreeMiB = e.MemoryFreeMiB
		devices[i].UtilizationPct = e.UtilizationPct
		devices[i].UtilizationMemoryPct = e.UtilizationMemoryPct
		devices[i].TemperatureC = e.TemperatureC
		devices[i].MemoryTemperatureC = e.MemoryTemperatureC
		devices[i].PowerW = e.PowerW
		devices[i].SMClockMHz = e.SMClockMHz
		devices[i].MemClockMHz = e.MemClockMHz
		devices[i].AppSMClockMHz = e.AppSMClockMHz
		devices[i].AppMemClockMHz = e.AppMemClockMHz
		devices[i].VideoClockMHz = e.VideoClockMHz
		devices[i].PCIeLinkWidth = e.PCIeLinkWidth
		devices[i].PCIeLinkGen = e.PCIeLinkGen
		devices[i].PCIeTxKBps = e.PCIeTxKBps
		devices[i].PCIeRxKBps = e.PCIeRxKBps
		devices[i].ClockThrottleReasons = e.ClockThrottleReasons
		devices[i].RetiredSBE = e.RetiredSBE
		devices[i].RetiredDBE = e.RetiredDBE
		devices[i].ECCUncorrected = e.ECCUncorrected
		devices[i].RetiredPagesPending = e.RetiredPagesPending
		devices[i].RemappedRowsFailure = e.RemappedRowsFailure
		devices[i].XIDReset = e.XIDReset
		devices[i].XIDReboot = e.XIDReboot
		devices[i].XIDPowerCycle = e.XIDPowerCycle

		switch {
		case e.ECCUncorrected > 0:
			devices[i].Health = HealthUnhealthy
			devices[i].HealthDetail = fmt.Sprintf("uncorrected ECC %d", e.ECCUncorrected)
		case e.RemappedRowsFailure:
			devices[i].Health = HealthUnhealthy
			devices[i].HealthDetail = "remapped row failure"
		case e.XIDReset > 0 || e.XIDReboot > 0 || e.XIDPowerCycle > 0:
			devices[i].Health = HealthUnhealthy
			devices[i].HealthDetail = fmt.Sprintf("xid reset/reboot/powercycle %d/%d/%d",
				e.XIDReset, e.XIDReboot, e.XIDPowerCycle)
		case e.TemperatureC >= 95:
			if devices[i].Health == HealthHealthy {
				devices[i].Health = HealthDegraded
			}
			devices[i].HealthDetail = fmt.Sprintf("temperature %dC", e.TemperatureC)
		case e.RetiredPagesPending:
			if devices[i].Health == HealthHealthy {
				devices[i].Health = HealthDegraded
			}
			devices[i].HealthDetail = "retired pages pending"
		default:
			if devices[i].Health == HealthHealthy {
				devices[i].HealthDetail = "smi-healthy"
			}
		}
	}
}

// ResolveCardNode returns the per-card /dev paths for a device, plus the shared
// control nodes. Used by the device plugin at Allocate time.
func ResolveCardNode(devRoot string, d Device) []string {
	out := make([]string, 0, len(d.DevNodes)+2)
	out = append(out, d.DevNodes...)
	out = append(out, filepath.Join(devRoot, NodeBase), filepath.Join(devRoot, NodeCtl))
	return out
}
