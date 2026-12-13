// Package nfd manages the Node Feature Discovery inputs the PPU stack needs.
//
// Boundary: this component owns the *configuration* (the worker config that
// widens the PCI class whitelist, and the NodeFeatureRule that produces
// ppu.example.com/device=true). It does not own NFD itself. Installing a second
// NFD next to an existing one is the classic way to get duplicated node labels
// that flap between two masters, and NFD is a general-purpose cluster service
// that usually already exists.
//
// Consequence: if NFD is absent the component reports NFDNotInstalled with a
// pointer to deploy/nfd/, and no node ever gets the device label. That is a
// loud failure, which is what we want.
package nfd

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
)

const (
	configMapName = "ppu-nfd-worker-conf"
	ruleName      = "ppu-detection"
)

// Component is the nodeFeature component.
type Component struct {
	Client    client.Client
	Namespace string
}

// New builds the component.
func New(c client.Client, namespace string) *Component {
	return &Component{Client: c, Namespace: namespace}
}

// Name implements component.Component.
func (c *Component) Name() string { return "nodeFeature" }

// DependsOn implements component.Component. nodeFeature is the root: nothing
// upstream of it exists.
func (c *Component) DependsOn() []string { return nil }

// Render returns the NFD worker config and the PPU detection rule.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	whitelist := p.Spec.NodeFeature.DeviceClassWhitelist
	if len(whitelist) == 0 {
		// 03 covers display/AI accelerators generically. The PPU reports
		// 0x0302; some SKUs report 0x0300 during early boot, so matching on the
		// whole class is safer than pinning the subclass.
		whitelist = []string{"03"}
	}

	workerConf := fmt.Sprintf(`core:
  sleepInterval: 30s
sources:
  pci:
    deviceClassWhitelist:
%s
    deviceLabelFields:
      - vendor
      - device
`, yamlList(whitelist, "      "))

	cm := component.BuildConfigMap(configMapName, c.Namespace, "nodeFeature", map[string]string{
		"nfd-worker.conf": workerConf,
	})

	rule := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "nfd.k8s-sigs.io/v1alpha1",
		"kind":       "NodeFeatureRule",
		"metadata": map[string]interface{}{
			"name": ruleName,
			"labels": map[string]interface{}{
				component.ManagedByLabel: component.FieldManager,
				component.PartOfLabel:    component.PartOfValue,
				component.ComponentLabel: "nodeFeature",
			},
		},
		"spec": map[string]interface{}{
			"rules": []interface{}{map[string]interface{}{
				"name": "t-head-ppu",
				"labels": map[string]interface{}{
					"ppu.example.com/device": "true",
					"ppu.example.com/vendor": "t-head",
				},
				"matchFeatures": []interface{}{map[string]interface{}{
					"feature": "pci.device",
					"matchExpressions": map[string]interface{}{
						"vendor": map[string]interface{}{"op": "In", "value": []interface{}{"1ded"}},
						"class":  map[string]interface{}{"op": "In", "value": []interface{}{"0302", "030000", "030200"}},
					},
				}},
			}},
		},
	}}
	rule.SetGroupVersionKind(schema.GroupVersionKind{
		Group: "nfd.k8s-sigs.io", Version: "v1alpha1", Kind: "NodeFeatureRule",
	})

	return []client.Object{cm, rule}, nil
}

// Status reports the component state.
//
// Ready means two things at once: the objects were rendered, and an NFD worker
// exists somewhere in the cluster to consume them. Checking the worker is what
// turns "we wrote a ConfigMap nobody reads" into a visible failure.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	// 1. Is NFD present?
	workers := &appsv1.DaemonSetList{}
	if err := c.Client.List(ctx, workers, client.MatchingLabels{"app": "nfd-worker"}); err != nil {
		return v1alpha1.ComponentStatus{}, err
	}
	if len(workers.Items) == 0 {
		// Fall back to a name-based lookup in the usual namespaces; NFD's chart
		// does not always set app=nfd-worker.
		for _, ns := range []string{"node-feature-discovery", "kube-system", "gpu-operator"} {
			ds := &appsv1.DaemonSet{}
			if err := c.Client.Get(ctx, client.ObjectKey{Name: "nfd-worker", Namespace: ns}, ds); err == nil {
				workers.Items = append(workers.Items, *ds)
				break
			}
		}
	}
	if len(workers.Items) == 0 {
		return component.ComponentStatusOf(c.Name(), v1alpha1.StateNotReady, "NFDNotInstalled",
			"no nfd-worker DaemonSet found; install NFD from deploy/nfd/ or set spec.nodeFeature.state=ignored"), nil
	}

	// 2. Are our objects there?
	rule := &unstructured.Unstructured{}
	rule.SetGroupVersionKind(schema.GroupVersionKind{Group: "nfd.k8s-sigs.io", Version: "v1alpha1", Kind: "NodeFeatureRule"})
	if err := c.Client.Get(ctx, client.ObjectKey{Name: ruleName}, rule); err != nil {
		return component.ComponentStatusOf(c.Name(), v1alpha1.StateNotReady, "NotFound",
			"NodeFeatureRule ppu-detection is missing"), nil
	}

	st := component.ComponentStatusOf(c.Name(), v1alpha1.StateReady, v1alpha1.ReasonNone, "")
	st.Message = fmt.Sprintf("nfd-worker running in %s", workers.Items[0].Namespace)
	return st, nil
}

// yamlList renders a string slice as YAML sequence entries at the given indent.
// Hand-rolled because the only YAML we emit is this three-line config block and
// a YAML library dependency for it would be silly.
func yamlList(items []string, indent string) string {
	out := ""
	for _, it := range items {
		out += indent + "- \"" + it + "\"\n"
	}
	return out
}
