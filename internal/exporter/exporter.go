// Package exporter renders Prometheus text-format metrics from an inventory
// snapshot.
//
// Why no prometheus/client_golang: the output is a handful of gauges, and the
// client library would grow a scratch image from ~15MB to ~30MB for no benefit.
// The exposition format is simple enough to emit directly, and emitting it
// ourselves keeps full control over metric names — which must match DCGM so
// that existing Grafana dashboards work unchanged.
package exporter

import (
	"bufio"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

// Snapshot is the data the /metrics handler renders. It is swapped atomically
// so scrapes never block discovery.
type Snapshot struct {
	Inventory *ppu.Inventory
	// SubsystemErrors maps subsystem name to its last non-fatal error. Empty
	// string means healthy.
	SubsystemErrors map[string]string
	// ScrapeError is set when discovery itself failed; ppu_exporter_up reflects
	// it so a stale snapshot cannot masquerade as fresh data.
	ScrapeError string
	// AllocatedPPUs and FreePPUs mirror the scheduler's accounting:
	// free = allocatable - Sum(Pod limits). They are not capacity/allocatable.
	AllocatedPPUs int
	FreePPUs      int
	UpdatedAt     time.Time
}

// Exporter holds the current snapshot and serves it.
type Exporter struct {
	mu        sync.RWMutex
	snap      Snapshot
	nodeName  string
	whitelist map[string]bool
}

// New builds an exporter with an empty snapshot.
func New() *Exporter {
	return &Exporter{snap: Snapshot{UpdatedAt: time.Now()}}
}

// SetNodeName sets the hostname label. The agent resolves the real node name
// from the downward API; os.Hostname() inside a pod is the pod name.
func (e *Exporter) SetNodeName(name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.nodeName = name
}

// Set replaces the snapshot.
func (e *Exporter) Set(inv *ppu.Inventory, subsystemErrors map[string]string, scrapeErr error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	errStr := ""
	if scrapeErr != nil {
		errStr = scrapeErr.Error()
	}
	e.snap = Snapshot{
		Inventory:       inv,
		SubsystemErrors: subsystemErrors,
		ScrapeError:     errStr,
		UpdatedAt:       time.Now(),
	}
}

// SetWhitelist loads a CSV family whitelist. The first column is the metric
// family; blank lines and '#' comments are ignored. An empty path disables
// filtering.
func (e *Exporter) SetWhitelist(path string) error {
	if strings.TrimSpace(path) == "" {
		e.mu.Lock()
		e.whitelist = nil
		e.mu.Unlock()
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	allow := map[string]bool{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name := strings.TrimSpace(strings.SplitN(line, ",", 2)[0])
		if name != "" {
			allow[name] = true
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if len(allow) == 0 {
		allow = nil
	}
	e.mu.Lock()
	e.whitelist = allow
	e.mu.Unlock()
	return nil
}

// SetAllocation updates the allocated/free card counts without touching the
// inventory snapshot.
func (e *Exporter) SetAllocation(allocated, free int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.snap.AllocatedPPUs = allocated
	e.snap.FreePPUs = free
}

// Handler serves the exposition format.
func (e *Exporter) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		e.mu.RLock()
		snap := e.snap
		nodeName := e.nodeName
		whitelist := e.whitelist
		e.mu.RUnlock()

		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		out := render(snap, nodeName)
		if whitelist != nil {
			out = filterMetrics(out, whitelist)
		}
		_, _ = w.Write([]byte(out))
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// render produces the text exposition. Metric names and label names follow the
// ACK/DCGM PPU exporter so existing Grafana dashboards and alerts keep working.
func render(s Snapshot, nodeName string) string {
	var b strings.Builder

	hostname := nodeName
	if hostname == "" {
		hostname, _ = os.Hostname()
	}

	header(&b, "ppu_exporter_up", "gauge", "1 if the last discovery pass produced a snapshot, 0 otherwise.")
	if s.ScrapeError == "" && s.Inventory != nil {
		metric(&b, "ppu_exporter_up", 1)
	} else {
		metric(&b, "ppu_exporter_up", 0)
	}

	header(&b, "ppu_exporter_last_scrape_timestamp_seconds", "gauge", "Unix time of the last successful snapshot update.")
	metric(&b, "ppu_exporter_last_scrape_timestamp_seconds", float64(s.UpdatedAt.Unix()))

	if s.Inventory == nil {
		return b.String()
	}
	inv := s.Inventory

	header(&b, "ppu_devices_total", "gauge", "Allocatable PPU cards on this node.")
	metric(&b, "ppu_devices_total", float64(len(inv.Allocatable())))

	header(&b, "ppu_pci_devices_total", "gauge", "PPU PCI functions seen in sysfs (may exceed allocatable).")
	metric(&b, "ppu_pci_devices_total", float64(len(inv.PCIDevices)))

	header(&b, "ppu_smi_available", "gauge", "1 when ppu-smi enrichment worked, 0 when metrics are device-node only.")
	if inv.SMIAvailable {
		metric(&b, "ppu_smi_available", 1)
	} else {
		metric(&b, "ppu_smi_available", 0)
	}

	// Node-scoped metrics use the same label set the ACK exporter emits.
	nodeL := nodeLabels(hostname)
	header(&b, "DCGM_FI_DEV_COUNT", "gauge", "total devices on the node.")
	metric(&b, "DCGM_FI_DEV_COUNT", float64(len(inv.Allocatable())), nodeL...)

	header(&b, "num_devices", "gauge", "Number of PPU devices on the node.")
	metric(&b, "num_devices", float64(len(inv.Allocatable())), nodeL...)

	header(&b, "allocated_num_devices", "gauge", "Number of PPU devices currently requested by Pods.")
	metric(&b, "allocated_num_devices", float64(s.AllocatedPPUs), nodeL...)

	header(&b, "ppu_devices_free", "gauge", "PPU devices available for new Pods (allocatable - requested).")
	metric(&b, "ppu_devices_free", float64(s.FreePPUs), nodeL...)

	mode := 0.0
	if s.AllocatedPPUs > 0 {
		// PPU is whole-card exclusive; 0 = none, 1 = exclusive, 2 = shared.
		mode = 1
	}
	header(&b, "DCGM_CUSTOM_ALLOCATE_MODE", "gauge", "Allocation mode (0 none, 1 exclusive, 2 shared).")
	metric(&b, "DCGM_CUSTOM_ALLOCATE_MODE", mode, nodeL...)

	header(&b, "ppu_device_health", "gauge", "1 if the card is Healthy, 0.5 Degraded, 0 otherwise.")
	for _, d := range inv.Devices {
		val := 0.0
		switch d.Health {
		case ppu.HealthHealthy:
			val = 1
		case ppu.HealthDegraded:
			val = 0.5
		}
		metric(&b, "ppu_device_health", val,
			"gpu", fmt.Sprintf("%d", d.Index),
			"device", fmt.Sprintf("nvidia%d", d.Index),
			"uuid", d.UUID,
			"model", d.Model,
			"status", string(d.Health),
			"detail", d.HealthDetail)
	}

	// Per-device metrics are only meaningful when ppu-smi answered. Emitting
	// zeros when the SDK is absent would make dashboards show a cold, idle
	// card instead of "no data".
	if !inv.SMIAvailable {
		header(&b, "ppu_agent_subsystem_last_error", "gauge", "1 when a subsystem's last error is non-empty.")
		renderSubsystemErrors(&b, s.SubsystemErrors)
		return b.String()
	}

	header(&b, "DCGM_FI_DEV_FB_TOTAL", "gauge", "Framebuffer total in MiB.")
	header(&b, "DCGM_FI_DEV_FB_USED", "gauge", "Framebuffer used in MiB.")
	header(&b, "DCGM_FI_DEV_FB_FREE", "gauge", "Framebuffer free in MiB.")
	header(&b, "DCGM_FI_DEV_GPU_UTIL", "gauge", "PPU compute utilization in percent.")
	header(&b, "DCGM_FI_DEV_MEM_COPY_UTIL", "gauge", "Memory utilization in percent.")
	header(&b, "DCGM_FI_DEV_GPU_TEMP", "gauge", "PPU die temperature in Celsius.")
	header(&b, "DCGM_FI_DEV_MEMORY_TEMP", "gauge", "Memory temperature in Celsius.")
	header(&b, "DCGM_FI_DEV_POWER_USAGE", "gauge", "Power draw in Watts.")
	header(&b, "DCGM_FI_DEV_SM_CLOCK", "gauge", "Compute clock in MHz.")
	header(&b, "DCGM_FI_DEV_MEM_CLOCK", "gauge", "Memory clock in MHz.")
	header(&b, "DCGM_FI_DEV_APP_SM_CLOCK", "gauge", "Application compute clock in MHz.")
	header(&b, "DCGM_FI_DEV_APP_MEM_CLOCK", "gauge", "Application memory clock in MHz.")
	header(&b, "DCGM_FI_DEV_VIDEO_CLOCK", "gauge", "Video clock in MHz.")
	header(&b, "DCGM_FI_DEV_PCIE_LINK_WIDTH", "gauge", "Current PCIe link width.")
	header(&b, "DCGM_FI_DEV_PCIE_LINK_GEN", "gauge", "Current PCIe link generation.")
	header(&b, "DCGM_FI_DEV_CLOCK_THROTTLE_REASONS", "gauge", "Clock throttle reason bitmask.")
	header(&b, "DCGM_FI_DEV_RETIRED_SBE", "gauge", "Retired pages with single-bit ECC errors.")
	header(&b, "DCGM_FI_DEV_RETIRED_DBE", "gauge", "Retired pages with double-bit ECC errors.")
	header(&b, "DCGM_FI_PROF_PCIE_TX_BYTES", "gauge", "PCIe TX throughput in bytes/s.")
	header(&b, "DCGM_FI_PROF_PCIE_RX_BYTES", "gauge", "PCIe RX throughput in bytes/s.")
	header(&b, "DCGM_FI_DEV_ECC_UNCORRECTED", "gauge", "Uncorrected ECC errors (volatile/aggregate max).")
	header(&b, "DCGM_FI_DEV_XID_ERRORS", "gauge", "Reset/reboot/power-cycle XID events.")
	header(&b, "DCGM_FI_DEV_RETIRED_PENDING", "gauge", "1 when retired pages are pending.")
	header(&b, "DCGM_FI_DEV_REMAPPED_FAILURE", "gauge", "1 when row remapping failed.")
	header(&b, "DCGM_FI_DEV_BAR1_TOTAL", "gauge", "Total BAR1 in MiB (PPU reports framebuffer size).")
	header(&b, "DCGM_FI_DEV_BAR1_USED", "gauge", "Used BAR1 in MiB.")
	// ACK/DCGM custom aliases used by existing PPU dashboards.
	header(&b, "DCGM_CUSTOM_DEV_FB_TOTAL", "gauge", "Total framebuffer memory in MiB (ACK custom alias).")
	header(&b, "DCGM_CUSTOM_DEV_FB_ALLOCATED", "gauge", "Framebuffer allocated ratio (0..1).")

	for _, d := range inv.Devices {
		l := deviceLabels(d, hostname, string(inv.DriverVersion))
		metric(&b, "DCGM_FI_DEV_FB_TOTAL", float64(d.MemoryMiB), l...)
		metric(&b, "DCGM_FI_DEV_FB_USED", float64(d.MemoryUsedMiB), l...)
		free := d.MemoryFreeMiB
		if free == 0 && d.MemoryMiB > 0 {
			free = d.MemoryMiB - d.MemoryUsedMiB
			if free < 0 {
				free = 0
			}
		}
		metric(&b, "DCGM_FI_DEV_FB_FREE", float64(free), l...)
		metric(&b, "DCGM_FI_DEV_GPU_UTIL", float64(d.UtilizationPct), l...)
		metric(&b, "DCGM_FI_DEV_MEM_COPY_UTIL", float64(d.UtilizationMemoryPct), l...)
		metric(&b, "DCGM_FI_DEV_GPU_TEMP", float64(d.TemperatureC), l...)
		metric(&b, "DCGM_FI_DEV_MEMORY_TEMP", float64(d.MemoryTemperatureC), l...)
		metric(&b, "DCGM_FI_DEV_POWER_USAGE", d.PowerW, l...)
		metric(&b, "DCGM_FI_DEV_SM_CLOCK", float64(d.SMClockMHz), l...)
		metric(&b, "DCGM_FI_DEV_MEM_CLOCK", float64(d.MemClockMHz), l...)
		metric(&b, "DCGM_FI_DEV_APP_SM_CLOCK", float64(d.AppSMClockMHz), l...)
		metric(&b, "DCGM_FI_DEV_APP_MEM_CLOCK", float64(d.AppMemClockMHz), l...)
		metric(&b, "DCGM_FI_DEV_VIDEO_CLOCK", float64(d.VideoClockMHz), l...)
		metric(&b, "DCGM_FI_DEV_PCIE_LINK_WIDTH", float64(d.PCIeLinkWidth), l...)
		metric(&b, "DCGM_FI_DEV_PCIE_LINK_GEN", float64(d.PCIeLinkGen), l...)
		metric(&b, "DCGM_FI_DEV_CLOCK_THROTTLE_REASONS", float64(d.ClockThrottleReasons), l...)
		metric(&b, "DCGM_FI_DEV_RETIRED_SBE", float64(d.RetiredSBE), l...)
		metric(&b, "DCGM_FI_DEV_RETIRED_DBE", float64(d.RetiredDBE), l...)
		metric(&b, "DCGM_FI_PROF_PCIE_TX_BYTES", d.PCIeTxKBps*1024, l...)
		metric(&b, "DCGM_FI_PROF_PCIE_RX_BYTES", d.PCIeRxKBps*1024, l...)
		metric(&b, "DCGM_FI_DEV_ECC_UNCORRECTED", float64(d.ECCUncorrected), l...)
		metric(&b, "DCGM_FI_DEV_XID_ERRORS", float64(d.XIDReset+d.XIDReboot+d.XIDPowerCycle), l...)
		metric(&b, "DCGM_FI_DEV_RETIRED_PENDING", boolFloat(d.RetiredPagesPending), l...)
		metric(&b, "DCGM_FI_DEV_REMAPPED_FAILURE", boolFloat(d.RemappedRowsFailure), l...)
		metric(&b, "DCGM_FI_DEV_BAR1_TOTAL", float64(d.MemoryMiB), l...)
		metric(&b, "DCGM_FI_DEV_BAR1_USED", float64(d.MemoryUsedMiB), l...)
		metric(&b, "DCGM_CUSTOM_DEV_FB_TOTAL", float64(d.MemoryMiB), l...)
		allocated := 0.0
		if d.MemoryMiB > 0 {
			allocated = float64(d.MemoryUsedMiB) / float64(d.MemoryMiB)
		}
		metric(&b, "DCGM_CUSTOM_DEV_FB_ALLOCATED", allocated, l...)
	}

	header(&b, "ppu_agent_subsystem_last_error", "gauge", "1 when a subsystem's last error is non-empty.")
	renderSubsystemErrors(&b, s.SubsystemErrors)
	return b.String()
}

// filterMetrics keeps only families present in allow. It works on the textual
// exposition so render() stays a pure, easy-to-test function.
func filterMetrics(out string, allow map[string]bool) string {
	var b strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		name := ""
		switch {
		case strings.HasPrefix(line, "# HELP "), strings.HasPrefix(line, "# TYPE "):
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				name = fields[2]
			}
		case strings.HasPrefix(line, "#"):
			// Other comments are not needed by scrapers.
			continue
		default:
			name = line
			if i := strings.IndexAny(name, "{ "); i >= 0 {
				name = name[:i]
			}
		}
		if name != "" && allow[name] {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func renderSubsystemErrors(b *strings.Builder, errs map[string]string) {
	keys := make([]string, 0, len(errs))
	for k := range errs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := 0.0
		if errs[k] != "" {
			v = 1
		}
		metric(b, "ppu_agent_subsystem_last_error", v, "subsystem", k)
	}
}

// nodeLabels matches the ACK exporter's node scope. Empty device labels are
// intentional: dashboards filter on __scope__="node".
func nodeLabels(hostname string) []string {
	return []string{
		"gpu", "",
		"UUID", "",
		"pci_bus_id", "",
		"device", "",
		"modelName", "",
		"hostname", hostname,
		"NodeName", hostname,
		"node", hostname,
		"node_name", hostname,
		"PodSource", "ecs",
		"__scope__", "node",
		"pod_source", "ecs",
	}
}

// deviceLabels matches the ACK exporter's device scope.
func deviceLabels(d ppu.Device, hostname, driverVersion string) []string {
	return []string{
		"gpu", fmt.Sprintf("%d", d.Index),
		"UUID", d.UUID,
		"pci_bus_id", longBDF(d.BDF),
		"pci_bus_id_short", d.BDF,
		"device", fmt.Sprintf("nvidia%d", d.Index),
		"modelName", d.Model,
		"hostname", hostname,
		"NodeName", hostname,
		"node", hostname,
		"node_name", hostname,
		"DriverVersion", driverVersion,
		"gpu_index", fmt.Sprintf("%d", d.Index),
		"PodSource", "ecs",
		"__scope__", "device",
		"pod_source", "ecs",
		"SupportDCGM", "Yes",
	}
}

// longBDF renders sysfs' 0000:ed:00.0 as the 8-digit uppercase domain form the
// official DCGM exporter uses: 00000000:ED:00.0.
func longBDF(bdf string) string {
	parts := strings.Split(bdf, ":")
	if len(parts) != 3 {
		return strings.ToUpper(bdf)
	}
	domain := strings.ToUpper(parts[0])
	for len(domain) < 8 {
		domain = "0" + domain
	}
	return domain + ":" + strings.ToUpper(parts[1]) + ":" + strings.ToUpper(parts[2])
}

func boolFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func header(b *strings.Builder, name, typ, help string) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
}

func metric(b *strings.Builder, name string, value float64, labels ...string) {
	b.WriteString(name)
	if len(labels) > 0 {
		b.WriteString("{")
		for i := 0; i+1 < len(labels); i += 2 {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(b, `%s=%q`, labels[i], escape(labels[i+1]))
		}
		b.WriteString("}")
	}
	fmt.Fprintf(b, " %g\n", value)
}

// escape implements the exposition format's label escaping: backslash, double
// quote and newline only.
func escape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}
