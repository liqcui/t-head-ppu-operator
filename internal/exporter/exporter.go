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
	"fmt"
	"net/http"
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
	UpdatedAt   time.Time
}

// Exporter holds the current snapshot and serves it.
type Exporter struct {
	mu   sync.RWMutex
	snap Snapshot
}

// New builds an exporter with an empty snapshot.
func New() *Exporter {
	return &Exporter{snap: Snapshot{UpdatedAt: time.Now()}}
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

// Handler serves the exposition format.
func (e *Exporter) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		e.mu.RLock()
		snap := e.snap
		e.mu.RUnlock()

		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(render(snap)))
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// render produces the text exposition. Metric naming follows DCGM Exporter so
// dashboards built for NVIDIA keep working with PPU data.
func render(s Snapshot) string {
	var b strings.Builder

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

	header(&b, "ppu_smi_available", "gauge", "1 when ppu-smi enrichment worked, 0 when metrics are node-existence only.")
	if inv.SMIAvailable {
		metric(&b, "ppu_smi_available", 1)
	} else {
		metric(&b, "ppu_smi_available", 0)
	}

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
			"device", fmt.Sprintf("%d", d.Index),
			"uuid", d.UUID,
			"model", d.Model,
			"status", string(d.Health),
			"detail", d.HealthDetail)
	}

	header(&b, "DCGM_FI_DEV_FB_TOTAL", "gauge", "Framebuffer total in MiB.")
	header(&b, "DCGM_FI_DEV_FB_USED", "gauge", "Framebuffer used in MiB.")
	header(&b, "DCGM_FI_DEV_FB_FREE", "gauge", "Framebuffer free in MiB.")
	header(&b, "DCGM_FI_DEV_GPU_UTIL", "gauge", "Compute utilization in percent.")
	header(&b, "DCGM_FI_DEV_GPU_TEMP", "gauge", "Die temperature in Celsius.")
	header(&b, "DCGM_FI_DEV_XID_ERRORS", "gauge", "Uncorrected ECC errors (closest PPU equivalent of XID severity).")

	for _, d := range inv.Devices {
		l := []string{
			"device", fmt.Sprintf("%d", d.Index),
			"uuid", d.UUID,
			"model", d.Model,
		}
		metric(&b, "DCGM_FI_DEV_FB_TOTAL", float64(d.MemoryMiB), l...)
		metric(&b, "DCGM_FI_DEV_FB_USED", float64(d.MemoryUsedMiB), l...)
		free := d.MemoryMiB - d.MemoryUsedMiB
		if free < 0 {
			free = 0
		}
		metric(&b, "DCGM_FI_DEV_FB_FREE", float64(free), l...)
		metric(&b, "DCGM_FI_DEV_GPU_UTIL", float64(d.UtilizationPct), l...)
		metric(&b, "DCGM_FI_DEV_GPU_TEMP", float64(d.TemperatureC), l...)
		metric(&b, "DCGM_FI_DEV_XID_ERRORS", float64(d.ECCUncorrected), l...)
	}

	header(&b, "ppu_agent_subsystem_last_error", "gauge", "1 when a subsystem's last error is non-empty.")
	keys := make([]string, 0, len(s.SubsystemErrors))
	for k := range s.SubsystemErrors {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := 0.0
		if s.SubsystemErrors[k] != "" {
			v = 1
		}
		metric(&b, "ppu_agent_subsystem_last_error", v, "subsystem", k)
	}

	return b.String()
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
