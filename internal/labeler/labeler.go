// Package labeler computes and patches the ppu.alibabacloud.com/gpu.* node label
// family.
//
// The DaemonSet is constrained to nodes that already carry a PPU presence label
// (NFD or the CubeStack installer), so non-PPU nodes never run it and do not get
// an installed=false label. That matches the operator's "labeler only on PPU
// nodes" policy while still keeping the label contract deterministic.
package labeler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"

	"github.com/liqcui/t-head-gpu-operator/internal/nodealloc"
	"github.com/liqcui/t-head-gpu-operator/internal/nodeinfo"
	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

// Labels is the exact set this component owns. Anything not listed here is
// somebody else's key and must never be touched: two writers on one label
// produce flapping that is very hard to diagnose.
type Labels map[string]string

// Compute derives the label set from an inventory.
//
// Contract (documented in README §3):
//
//	gpu.installed  true|false   always written
//	gpu.count      0..N         allocatable cards
//	gpu.product    M890P|810E   from facts, then inventory
//	gpu.family     gpgpu2|...   from facts only (not detectable at runtime)
//	gpu.memory     64GB|96GB    from facts only
//	gpu.mode       passthrough|vfio|unbound
//	vendor         t-head       static
func Compute(inv *ppu.Inventory, facts ppu.NodeFacts, prefix string) Labels {
	prefix = normalizePrefix(prefix)
	l := Labels{}

	alloc := inv.Allocatable()
	count := len(alloc)

	l[prefix+"gpu.installed"] = boolStr(count > 0)
	l[prefix+"gpu.count"] = fmt.Sprintf("%d", count)
	l[prefix+"vendor"] = "t-head"

	model := dominantModel(alloc)
	boardFacts := nodeinfo.FromBoardType(model)

	product := facts.Product
	if product == "" {
		product = boardFacts.Product
	}
	if product != "" {
		l[prefix+"gpu.product"] = sanitize(product)
	}
	if model != "" {
		l[prefix+"gpu.board"] = sanitize(model)
	}

	family := facts.Family
	if family == "" {
		family = boardFacts.Family
	}
	if family != "" {
		l[prefix+"gpu.family"] = sanitize(family)
	}

	memory := facts.Memory
	if memory == "" && len(alloc) > 0 && alloc[0].MemoryMiB > 0 {
		// ppu-smi reports MiB; labels are easier to consume in GiB.
		memory = fmt.Sprintf("%dGiB", (alloc[0].MemoryMiB+1023)/1024)
	}
	if memory != "" {
		l[prefix+"gpu.memory"] = sanitize(memory)
	}

	if len(inv.Devices) > 0 {
		l[prefix+"gpu.mode"] = boundMode(inv.Devices[0])
	} else {
		l[prefix+"gpu.mode"] = "none"
	}

	return l
}

// DriverLabels is a separate function because the driver facts belong to the
// driver component, not the labeler. Keeping the split explicit is what stops
// the two components from fighting over gpu.ready.
func DriverLabels(inv *ppu.Inventory, missingModules []string, prefix string) Labels {
	prefix = normalizePrefix(prefix)
	l := Labels{}

	ready := len(missingModules) == 0 && inv.DriverVersion != ""
	l[prefix+"gpu.ready"] = boolStr(ready)

	if inv.DriverVersion != "" {
		major, minor, patch := splitVersion(inv.DriverVersion)
		l[prefix+"gpu.driver.major"] = major
		l[prefix+"gpu.driver.minor"] = minor
		l[prefix+"gpu.driver.patch"] = patch
	}
	return l
}

// Patcher applies labels with a JSON merge patch, which merges per key. A
// strategic-merge or full object update would clobber concurrent writers.
type Patcher struct {
	Client       kubernetes.Interface
	NodeName     string
	Prefix       string
	FactsPath    string
	ResourceName string
	last         Labels
	lastAt       time.Time
}

// Sync computes and applies labels if they changed since the last call.
func (p *Patcher) Sync(ctx context.Context, inv *ppu.Inventory) error {
	facts := ppu.ReadFacts(p.FactsPath)
	next := Compute(inv, facts, p.Prefix)

	// allocatable is the node's total capacity and never decreases when a Pod
	// is scheduled (Kubernetes accounting lives in the scheduler). Expose the
	// live allocated/free counts explicitly instead.
	if allocated, err := nodealloc.AllocatedPPUs(ctx, p.Client, p.NodeName, p.ResourceName); err != nil {
		klog.Warningf("count allocated PPUs: %v", err)
	} else {
		next[labelKey(p.Prefix, "gpu.allocated")] = fmt.Sprintf("%d", allocated)
		free := len(inv.Allocatable()) - allocated
		if free < 0 {
			free = 0
		}
		next[labelKey(p.Prefix, "gpu.free")] = fmt.Sprintf("%d", free)
	}

	// gpu.ready is owned by the driver component; only merge it when this
	// patcher is running in driver mode (Prefix is the same either way, so the
	// caller decides by passing ready=false labels explicitly).
	if p.last != nil && equalLabels(p.last, next) && time.Since(p.lastAt) < 5*time.Minute {
		return nil
	}

	patch, err := json.Marshal(map[string]interface{}{
		"metadata": map[string]interface{}{"labels": map[string]string(next)},
	})
	if err != nil {
		return fmt.Errorf("marshal label patch: %w", err)
	}

	_, err = p.Client.CoreV1().Nodes().Patch(ctx, p.NodeName, types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("patch node %s labels: %w", p.NodeName, err)
	}

	p.last = next
	p.lastAt = time.Now()
	klog.Infof("node labels synced: installed=%s count=%s allocated=%s free=%s",
		next[labelKey(p.Prefix, "gpu.installed")],
		next[labelKey(p.Prefix, "gpu.count")],
		next[labelKey(p.Prefix, "gpu.allocated")],
		next[labelKey(p.Prefix, "gpu.free")])
	return nil
}

// PatchReady is used by the driver component to publish gpu.ready independently
// of the labeler's own cadence.
func PatchReady(ctx context.Context, client kubernetes.Interface, nodeName, prefix string, ready bool, driverVersion string) error {
	labels := map[string]string{labelKey(prefix, "gpu.ready"): boolStr(ready)}
	if driverVersion != "" {
		major, minor, patch := splitVersion(driverVersion)
		labels[labelKey(prefix, "gpu.driver.major")] = major
		labels[labelKey(prefix, "gpu.driver.minor")] = minor
		labels[labelKey(prefix, "gpu.driver.patch")] = patch
	}
	body, err := json.Marshal(map[string]interface{}{
		"metadata": map[string]interface{}{"labels": labels},
	})
	if err != nil {
		return err
	}
	_, err = client.CoreV1().Nodes().Patch(ctx, nodeName, types.MergePatchType, body, metav1.PatchOptions{})
	return err
}

// PatchCondition publishes the PPUReady node condition.
//
// Only the node-side agent knows what kubelet actually accepted, so the
// condition is written here rather than computed by the manager.
func PatchCondition(ctx context.Context, client kubernetes.Interface, nodeName string, ready bool, reason, message string) error {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
		reason = "PPUReady"
		message = "device plugin registered and device count matches"
	}

	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		node, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil {
			return err
		}

		now := metav1.Now()
		cond := corev1.NodeCondition{
			Type:               "PPUReady",
			Status:             status,
			Reason:             reason,
			Message:            message,
			LastHeartbeatTime:  now,
			LastTransitionTime: now,
		}
		for i := range node.Status.Conditions {
			if node.Status.Conditions[i].Type == cond.Type {
				if node.Status.Conditions[i].Status == cond.Status {
					cond.LastTransitionTime = node.Status.Conditions[i].LastTransitionTime
				}
				node.Status.Conditions[i] = cond
				_, err := client.CoreV1().Nodes().UpdateStatus(ctx, node, metav1.UpdateOptions{})
				return err
			}
		}
		node.Status.Conditions = append(node.Status.Conditions, cond)
		_, err = client.CoreV1().Nodes().UpdateStatus(ctx, node, metav1.UpdateOptions{})
		return err
	})
}

func dominantModel(devices []ppu.Device) string {
	counts := map[string]int{}
	best, bestN := "", 0
	for _, d := range devices {
		if d.Model == "" {
			continue
		}
		counts[d.Model]++
		if counts[d.Model] > bestN {
			best, bestN = d.Model, counts[d.Model]
		}
	}
	return best
}

func boundMode(d ppu.Device) string {
	switch d.BoundDriver {
	case "alipci", "alixpu":
		// alipci is the real PCI driver name on M890P; alixpu is the KMD
		// module name used by some images.
		return "passthrough"
	case "vfio-pci":
		return "vfio"
	case "":
		return "unbound"
	default:
		return sanitize(d.BoundDriver)
	}
}

// sanitize makes a value legal in a Kubernetes label value (alnum, '-', '_',
// '.', max 63 chars, must start/end alnum).
func sanitize(v string) string {
	v = strings.TrimSpace(v)
	out := make([]rune, 0, len(v))
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			out = append(out, r)
		default:
			out = append(out, '-')
		}
	}
	s := strings.Trim(string(out), "-._")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-._")
	}
	return s
}

func splitVersion(v string) (string, string, string) {
	parts := strings.SplitN(strings.TrimSpace(v), ".", 3)
	for len(parts) < 3 {
		parts = append(parts, "0")
	}
	return sanitize(parts[0]), sanitize(parts[1]), sanitize(parts[2])
}

func normalizePrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ppu.DefaultLabelPrefix
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func labelKey(prefix, key string) string { return normalizePrefix(prefix) + key }

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func equalLabels(a, b Labels) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
