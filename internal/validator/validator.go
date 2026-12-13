// Package validator implements the pre-flight checks that decide whether a node
// may advertise PPU capacity, and the post-deploy checks that prove the whole
// chain works.
//
// Two different jobs, deliberately in one package because they share the same
// rule vocabulary:
//
//	Preflight  - runs inside the agent before the device plugin registers.
//	PostDeploy - runs as a Job after rollout; starts a real Pod and asserts it
//	             can see an allocated card.
package validator

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

// Check is one rule outcome.
type Check struct {
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	Detail   string `json:"detail,omitempty"`
	Blocking bool   `json:"blocking"`
}

// Report is the full result. Preflight fails if any Blocking check failed.
type Report struct {
	Checks    []Check   `json:"checks"`
	CheckedAt time.Time `json:"checkedAt"`
}

// OK reports whether all blocking checks passed.
func (r Report) OK() bool {
	for _, c := range r.Checks {
		if c.Blocking && !c.OK {
			return false
		}
	}
	return true
}

// FirstFailure returns the reason for the first blocking failure, or "".
func (r Report) FirstFailure() string {
	for _, c := range r.Checks {
		if c.Blocking && !c.OK {
			if c.Detail != "" {
				return fmt.Sprintf("%s: %s", c.Name, c.Detail)
			}
			return c.Name
		}
	}
	return ""
}

// MissingModules lists required kernel modules that are not loaded.
func MissingModules(inv *ppu.Inventory) []string {
	out := make([]string, 0, 3)
	for _, m := range []string{ppu.ModulePCI, ppu.ModuleXPU, ppu.ModulePeerMem} {
		// Presence is authoritative. A loaded module without a version
		// attribute is not missing; older KMD builds omit it.
		if present, ok := inv.ModulesPresent[m]; ok {
			if !present {
				out = append(out, m)
			}
			continue
		}
		if strings.TrimSpace(inv.Modules[m]) == "" {
			out = append(out, m)
		}
	}
	return out
}

// Preflight runs the blocking rules. Any failure means: do not register.
//
// The rule set is the same seven groups documented in docs/architecture and in
// the upstream ppu-doctor.sh, but evaluated in-process so that the device plugin
// and the operator cannot disagree about whether a node is usable.
func Preflight(inv *ppu.Inventory, minDriverVersion string) Report {
	r := Report{CheckedAt: time.Now()}

	r.Checks = append(r.Checks, Check{
		Name:     "kernel-modules",
		OK:       len(MissingModules(inv)) == 0,
		Detail:   strings.Join(MissingModules(inv), ","),
		Blocking: true,
	})

	r.Checks = append(r.Checks, Check{
		Name:     "driver-version",
		OK:       inv.DriverVersion != "" && versionAtLeast(inv.DriverVersion, minDriverVersion),
		Detail:   fmt.Sprintf("have=%q min=%q", inv.DriverVersion, minDriverVersion),
		Blocking: minDriverVersion != "",
	})

	r.Checks = append(r.Checks, Check{
		Name:     "driver-visible-devices",
		OK:       len(inv.Devices) > 0,
		Detail:   fmt.Sprintf("%d device(s) reported by driver", len(inv.Devices)),
		Blocking: true,
	})

	r.Checks = append(r.Checks, Check{
		Name:     "allocatable-devices",
		OK:       len(inv.Allocatable()) > 0,
		Detail:   fmt.Sprintf("%d allocatable of %d total", len(inv.Allocatable()), len(inv.Devices)),
		Blocking: true,
	})

	// A count mismatch is a warning, not a blocker: a node with 7 usable cards
	// out of 8 should still serve. Blocking here would take a whole node out of
	// service for one bad card, which is worse operationally.
	r.Checks = append(r.Checks, Check{
		Name:     "pci-driver-count",
		OK:       len(inv.PCIDevices) == 0 || len(inv.PCIDevices) == len(inv.Devices),
		Detail:   fmt.Sprintf("pci=%d driver=%d", len(inv.PCIDevices), len(inv.Devices)),
		Blocking: false,
	})

	return r
}

// PostDeploy validates the end-to-end path from a running Pod's point of view.
// The arguments describe what the Pod observed, because only the Pod can see
// its own /dev.
func PostDeploy(expectedCards int, observedNodes []string, ppuSmiCards int) Report {
	r := Report{CheckedAt: time.Now()}

	r.Checks = append(r.Checks, Check{
		Name:     "device-nodes-in-container",
		OK:       len(observedNodes) >= expectedCards+2, // cards + alixpu + alixpu_ctl
		Detail:   fmt.Sprintf("expected>=%d got %d: %v", expectedCards+2, len(observedNodes), observedNodes),
		Blocking: true,
	})

	r.Checks = append(r.Checks, Check{
		Name:     "ppu-smi-sees-card",
		OK:       ppuSmiCards >= expectedCards,
		Detail:   fmt.Sprintf("ppu-smi reports %d card(s), expected %d", ppuSmiCards, expectedCards),
		Blocking: false,
	})

	return r
}

// versionAtLeast compares dotted numeric versions. Non-numeric suffixes are
// ignored ("2.3.0-rc1" -> 2.3.0) because the KMD does not use semver strictly.
func versionAtLeast(have, want string) bool {
	if want == "" {
		return true
	}
	h := numericParts(have)
	w := numericParts(want)
	for i := 0; i < 3; i++ {
		hi, wi := 0, 0
		if i < len(h) {
			hi = h[i]
		}
		if i < len(w) {
			wi = w[i]
		}
		if hi != wi {
			return hi > wi
		}
	}
	return true
}

func numericParts(v string) []int {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	fields := strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '-' || r == '+' })
	out := make([]int, 0, 3)
	for _, f := range fields {
		n := 0
		seen := false
		for _, r := range f {
			if r < '0' || r > '9' {
				break
			}
			n = n*10 + int(r-'0')
			seen = true
		}
		if !seen {
			break
		}
		out = append(out, n)
		if len(out) == 3 {
			break
		}
	}
	return out
}

// Gate is the small wrapper the agent uses: return an error (and therefore skip
// device plugin registration) when preflight fails.
func Gate(ctx context.Context, inv *ppu.Inventory, minDriverVersion string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	r := Preflight(inv, minDriverVersion)
	if !r.OK() {
		return fmt.Errorf("preflight failed: %s", r.FirstFailure())
	}
	return nil
}
