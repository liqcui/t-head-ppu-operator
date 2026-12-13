// Package topology publishes the NUMA/PCIe grouping of PPU cards as a node
// annotation.
//
// Scope honesty: this is *affinity data*, not ICN interconnect discovery. Real
// ICN link quality needs `ppu-smi topo` (or an ICN management tool) which lives
// in the SDK and is not available to a scratch image. What we can prove from
// sysfs is which NUMA node each card hangs off, which is already enough to keep
// a multi-card job on one socket.
package topology

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

// Report is the annotation payload. Versioned so that a future format change
// does not break consumers silently.
type Report struct {
	Version     int         `json:"version"`
	GeneratedAt time.Time   `json:"generatedAt"`
	NUMAGroups  []NUMAGroup `json:"numaGroups"`
	// Unverified is true when at least one card had no NUMA mapping, so
	// consumers know the grouping is partial.
	Unverified bool `json:"unverified,omitempty"`
	// Note documents known gaps in one line, e.g. "ICN link quality not probed".
	Note string `json:"note,omitempty"`
}

// NUMAGroup is one NUMA node and the cards attached to it.
type NUMAGroup struct {
	NUMA      int      `json:"numa"`
	DeviceIDs []string `json:"deviceIds"`
	BDFs      []string `json:"bdfs"`
}

// AnnotationKey is where the report is stored.
func AnnotationKey(prefix string) string {
	if prefix == "" {
		prefix = ppu.DefaultLabelPrefix
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return prefix + "topology"
}

// Build groups allocatable devices by NUMA node.
func Build(inv *ppu.Inventory) Report {
	groups := map[int]*NUMAGroup{}
	unverified := false

	for _, d := range inv.Allocatable() {
		if d.NUMA < 0 {
			unverified = true
			continue
		}
		g, ok := groups[d.NUMA]
		if !ok {
			g = &NUMAGroup{NUMA: d.NUMA}
			groups[d.NUMA] = g
		}
		g.DeviceIDs = append(g.DeviceIDs, d.ID())
		g.BDFs = append(g.BDFs, d.BDF)
	}

	out := Report{
		Version:     1,
		GeneratedAt: time.Now().UTC(),
		NUMAGroups:  make([]NUMAGroup, 0, len(groups)),
		Unverified:  unverified,
		Note:        "NUMA grouping from sysfs; ICN link quality requires ppu-smi topo and is not probed",
	}
	for _, g := range groups {
		sort.Strings(g.DeviceIDs)
		sort.Strings(g.BDFs)
		out.NUMAGroups = append(out.NUMAGroups, *g)
	}
	sort.Slice(out.NUMAGroups, func(i, j int) bool { return out.NUMAGroups[i].NUMA < out.NUMAGroups[j].NUMA })
	return out
}

// Annotate writes the report to the node. The patch is a merge patch keyed by
// annotation name so other writers' annotations survive.
//
// The report contains a timestamp, so a naive implementation would patch the
// node on every 5s discovery tick. Compare everything except GeneratedAt and
// skip the write when the grouping is unchanged.
func Annotate(ctx context.Context, client kubernetes.Interface, nodeName, prefix string, inv *ppu.Inventory) error {
	report := Build(inv)
	key := AnnotationKey(prefix)

	node, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get node %s: %w", nodeName, err)
	}
	if existing, ok := node.Annotations[key]; ok {
		var old Report
		if json.Unmarshal([]byte(existing), &old) == nil && sameGrouping(old, report) {
			return nil
		}
	}

	body, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("marshal topology: %w", err)
	}

	patch, err := json.Marshal(map[string]interface{}{
		"metadata": map[string]interface{}{
			"annotations": map[string]string{key: string(body)},
		},
	})
	if err != nil {
		return err
	}

	_, err = client.CoreV1().Nodes().Patch(ctx, nodeName, types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("patch topology annotation: %w", err)
	}
	return nil
}

func sameGrouping(a, b Report) bool {
	a.GeneratedAt = time.Time{}
	b.GeneratedAt = time.Time{}
	return reflect.DeepEqual(a, b)
}

// Parse is used by the scheduler/manager side and by tests.
func Parse(s string) (Report, error) {
	var r Report
	err := json.Unmarshal([]byte(s), &r)
	return r, err
}
