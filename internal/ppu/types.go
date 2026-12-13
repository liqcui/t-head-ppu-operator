// Package ppu is the single source of truth about T-Head PPU hardware present
// on a node.
//
// Design rule: this package knows nothing about Kubernetes. It reads sysfs,
// procfs and /dev and returns plain structs. That keeps it unit-testable
// against captured fixtures and prevents control-plane concerns from leaking
// into device facts.
//
// Nothing here installs, loads or resets a device. If a card is broken we
// report it; fixing it is a host-ops action.
package ppu

import (
	"time"
)

// PCI identity of a Zhenwu PPU. Confirmed values: 0x1ded is the T-Head PCI
// vendor ID, 0x0302 the display/AI accelerator class used by AI Stack
// discovery. Do not replace these with guesses from other vendors.
const (
	PCIVendorID = "0x1ded"
	PCIClass    = "0x0302"
	// PCIDeviceID is the Zhenwu PPU PCI device ID observed on M890P
	// (lspci: 1ded:6005). It is used as a fallback for early-boot SKUs that
	// report a generic PCI class before the driver binds.
	PCIDeviceID = "0x6005"

	// DefaultResourceName matches the ACK plugin and the official
	// t-head/ppu-scheduler-action so that existing manifests keep working.
	DefaultResourceName = "alibabacloud.com/ppu"

	// DefaultLabelPrefix is used for node facts written by the labeler.
	DefaultLabelPrefix = "ppu.alibabacloud.com/"

	// DefaultFactsPath is populated by the provisioning image, never by the
	// operator. Missing file is normal.
	DefaultFactsPath = "/etc/ppu/node-facts.json"

	// Kernel modules that must all be loaded for a card to be usable. They
	// must be the same build; a partial load leaves a device node that cannot
	// be opened, which is worse than no device node at all.
	ModulePCI     = "alipci"
	ModuleXPU     = "alixpu"
	ModulePeerMem = "alixpu_peermem"

	// Shared control nodes required by every card. These are not per-card.
	NodeBase = "alixpu"
	NodeCtl  = "alixpu_ctl"
	// CardNodePattern is the per-card isolation node.
	CardNodePattern = "alixpu_ppu*"
)

// Health is a graded judgement, not a boolean. "Unknown" is deliberately
// distinct from "Healthy": an unreadable card is not allocatable.
type Health string

const (
	HealthHealthy   Health = "Healthy"
	HealthDegraded  Health = "Degraded"
	HealthUnhealthy Health = "Unhealthy"
	HealthUnknown   Health = "Unknown"
)

// Allocatable reports whether the device may be handed to a Pod.
//
// Degraded cards stay allocatable on purpose: a high corrected-ECC count is a
// reason to alert, not a reason to take capacity away from the cluster.
func (h Health) Allocatable() bool {
	return h == HealthHealthy || h == HealthDegraded
}

// Device is one usable PPU card.
type Device struct {
	// Index is the enumeration index reported to kubelet. It is position in
	// the sorted-by-minor list, not the /dev suffix. Keeping these separate is
	// what allows a stable device ID across reboots.
	Index int `json:"index"`
	// UUID is the card UUID when the driver exposes one, otherwise the PCI BDF.
	UUID string `json:"uuid"`
	// BDF is the PCI bus:device.function, e.g. 0000:3b:00.0.
	BDF string `json:"bdf"`
	// Minor is the driver device minor from /proc/driver/alixpu/ppus/*.
	Minor int `json:"minor"`
	// DevNodes are the /dev paths injected on Allocate, per-card node first.
	DevNodes []string `json:"devNodes"`
	// NUMA is the NUMA node the card is attached to, -1 when unknown.
	NUMA int `json:"numa"`
	// Model is the board product name as reported by the driver, if known.
	Model string `json:"model,omitempty"`
	// Architecture is the product architecture (ppu-smi: "Beethoven").
	Architecture string `json:"architecture,omitempty"`
	// Serial is the board serial number, when the SDK exposes it.
	Serial string `json:"serial,omitempty"`
	// Firmware is the PPU firmware version, when known.
	Firmware string `json:"firmware,omitempty"`
	// MemoryMiB is the total framebuffer size when known, 0 otherwise.
	MemoryMiB int `json:"memoryMiB,omitempty"`
	// MemoryUsedMiB, MemoryFreeMiB, UtilizationPct, UtilizationMemoryPct,
	// TemperatureC, MemoryTemperatureC, PowerW, SMClockMHz and MemClockMHz are
	// only populated when ppu-smi enrichment is enabled. Zero means "not
	// measured", which is why the exporter carries an explicit smi_available
	// flag instead of treating zero as a real reading.
	MemoryUsedMiB        int     `json:"memoryUsedMiB,omitempty"`
	MemoryFreeMiB        int     `json:"memoryFreeMiB,omitempty"`
	UtilizationPct       int     `json:"utilizationPct,omitempty"`
	UtilizationMemoryPct int     `json:"utilizationMemoryPct,omitempty"`
	TemperatureC         int     `json:"temperatureC,omitempty"`
	MemoryTemperatureC   int     `json:"memoryTemperatureC,omitempty"`
	PowerW               float64 `json:"powerW,omitempty"`
	SMClockMHz           int     `json:"smClockMHz,omitempty"`
	MemClockMHz          int     `json:"memClockMHz,omitempty"`
	AppSMClockMHz        int     `json:"appSmClockMHz,omitempty"`
	AppMemClockMHz       int     `json:"appMemClockMHz,omitempty"`
	VideoClockMHz        int     `json:"videoClockMHz,omitempty"`
	PCIeLinkWidth        int     `json:"pcieLinkWidth,omitempty"`
	PCIeLinkGen          int     `json:"pcieLinkGen,omitempty"`
	PCIeTxKBps           float64 `json:"pcieTxKBps,omitempty"`
	PCIeRxKBps           float64 `json:"pcieRxKBps,omitempty"`
	ClockThrottleReasons int     `json:"clockThrottleReasons,omitempty"`
	RetiredSBE           int     `json:"retiredSBE,omitempty"`
	RetiredDBE           int     `json:"retiredDBE,omitempty"`
	ECCUncorrected       int     `json:"eccUncorrected,omitempty"`
	RetiredPagesPending  bool    `json:"retiredPagesPending,omitempty"`
	RemappedRowsFailure  bool    `json:"remappedRowsFailure,omitempty"`
	XIDReset             int     `json:"xidReset,omitempty"`
	XIDReboot            int     `json:"xidReboot,omitempty"`
	XIDPowerCycle        int     `json:"xidPowerCycle,omitempty"`

	Health       Health `json:"health"`
	HealthDetail string `json:"healthDetail,omitempty"`

	// BoundDriver is the PCI driver the device is bound to: alixpu, vfio-pci,
	// or empty when unbound. It matters because a vfio-bound card is invisible
	// to the KMD and therefore not allocatable.
	BoundDriver string `json:"boundDriver,omitempty"`
}

// ID returns the identifier used as the device plugin device ID.
func (d Device) ID() string {
	if d.UUID != "" {
		return d.UUID
	}
	return "ppu-" + itoa(d.Index)
}

// PCIDevice is one PCI function matched to the PPU vendor ID.
type PCIDevice struct {
	BDF      string `json:"bdf"`
	Vendor   string `json:"vendor"`
	Device   string `json:"device"`
	Class    string `json:"class"`
	Driver   string `json:"driver,omitempty"`
	NUMANode int    `json:"numaNode"`
}

// Inventory is an immutable snapshot of the node's PPU facts.
//
// Every subsystem (device plugin, labeler, exporter, topology) consumes the
// same snapshot. That is the whole reason the node agent is a single process:
// four independent scans drift apart the moment a card is hot-plugged.
type Inventory struct {
	Devices       []Device          `json:"devices"`
	PCIDevices    []PCIDevice       `json:"pciDevices"`
	DriverVersion string            `json:"driverVersion,omitempty"`
	Modules       map[string]string `json:"modules,omitempty"`
	// ModulesPresent distinguishes "module absent" from "module loaded but it
	// has no version attribute". The latter is common for older KMD builds and
	// must not be treated as a missing module.
	ModulesPresent map[string]bool `json:"modulesPresent,omitempty"`
	SMIAvailable   bool            `json:"smiAvailable"`
	Warnings       []string        `json:"warnings,omitempty"`
	ScannedAt      time.Time       `json:"scannedAt"`
}

// Allocatable returns the devices that may be reported to kubelet.
func (inv *Inventory) Allocatable() []Device {
	out := make([]Device, 0, len(inv.Devices))
	for _, d := range inv.Devices {
		if d.Health.Allocatable() {
			out = append(out, d)
		}
	}
	return out
}

// ByNUMA groups allocatable devices by NUMA node.
func (inv *Inventory) ByNUMA() map[int][]Device {
	out := map[int][]Device{}
	for _, d := range inv.Allocatable() {
		out[d.NUMA] = append(out[d.NUMA], d)
	}
	return out
}

// Models counts devices per board product.
func (inv *Inventory) Models() map[string]int {
	out := map[string]int{}
	for _, d := range inv.Allocatable() {
		model := d.Model
		if model == "" {
			model = "unknown"
		}
		out[model]++
	}
	return out
}

// ModuleVersions returns the version of each required module. A missing module
// maps to "".
func (inv *Inventory) ModuleVersions() map[string]string {
	out := make(map[string]string, 3)
	for _, m := range []string{ModulePCI, ModuleXPU, ModulePeerMem} {
		out[m] = inv.Modules[m]
	}
	return out
}

// NodeFacts is the static JSON written by the provisioning image at
// DefaultFactsPath. Only non-empty fields override auto-detected values.
type NodeFacts struct {
	Product string `json:"product,omitempty"`
	Family  string `json:"family,omitempty"`
	Memory  string `json:"memory,omitempty"`
	Driver  string `json:"driver,omitempty"`
}

// small helpers kept local to avoid importing strconv everywhere.
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}
