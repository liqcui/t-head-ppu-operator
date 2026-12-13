// Package nfd manages the Node Feature Discovery inputs the PPU stack needs.
//
// Boundary: this component owns the *configuration* (the worker config that
// widens the PCI class whitelist, and the NodeFeatureRule that produces
// ppu.alibabacloud.com/device=true). It does not own NFD itself. Installing a second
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
	ruleName = "ppu-detection"
	// reuseRuleName is the rule shipped by the CubeStack installer in
	// nfd-operator. When reuseExisting is true we consume its
	// thead.com/ppu.present label instead of creating a second rule.
	reuseRuleName = "thead-ppu-presence"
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

// Render returns the PPU detection rule.
//
// It deliberately does not create a worker ConfigMap. NFD's worker config
// lives in the NFD namespace (nfd-operator in the reference cluster) and the
// worker DaemonSet mounts that one by name; a ConfigMap written into the
// operator namespace cannot be mounted cross-namespace. The real cluster
// already reports pci-0302_1ded.present with the default config, so the rule
// alone is sufficient. reuseExisting=true is the escape hatch for clusters
// that already ship thead-ppu-presence.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	if p.Spec.NodeFeature.ReuseExisting {
		return nil, nil
	}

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
					"ppu.alibabacloud.com/device": "true",
					"ppu.alibabacloud.com/vendor": "t-head",
				},
				"matchFeatures": []interface{}{map[string]interface{}{
					"feature": "pci.device",
					"matchExpressions": map[string]interface{}{
						"vendor": map[string]interface{}{"op": "In", "value": []interface{}{"1ded"}},
						// ppu-smi/NFD report the 4-digit class (0302) and
						// sysfs the 6-digit class (030200); accept both.
						// Excluding the NVMe 0108 class is the point.
						"class": map[string]interface{}{"op": "In", "value": []interface{}{"0302", "030200"}},
					},
				}},
			}},
		},
	}}
	rule.SetGroupVersionKind(schema.GroupVersionKind{
		Group: "nfd.k8s-sigs.io", Version: "v1alpha1", Kind: "NodeFeatureRule",
	})

	return []client.Object{rule}, nil
}

// Status reports the component state.
//
// Ready means two things at once: the rule was rendered (or an existing rule
// is being reused), and an NFD worker exists somewhere in the cluster to
// consume it. Checking the worker is what turns "we wrote a rule nobody
// reads" into a visible failure.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	ns, workers := c.findWorker(ctx)
	if workers == "" {
		return component.ComponentStatusOf(c.Name(), v1alpha1.StateNotReady, "NFDNotInstalled",
			"no NFD worker DaemonSet found; install NFD or set spec.nodeFeature.state=ignored"), nil
	}

	name := ruleName
	if p.Spec.NodeFeature.ReuseExisting {
		name = reuseRuleName
	}
	rule := &unstructured.Unstructured{}
	rule.SetGroupVersionKind(schema.GroupVersionKind{Group: "nfd.k8s-sigs.io", Version: "v1alpha1", Kind: "NodeFeatureRule"})
	if err := c.Client.Get(ctx, client.ObjectKey{Name: name}, rule); err != nil {
		return component.ComponentStatusOf(c.Name(), v1alpha1.StateNotReady, "NotFound",
			"NodeFeatureRule "+name+" is missing"), nil
	}

	st := component.ComponentStatusOf(c.Name(), v1alpha1.StateReady, v1alpha1.ReasonNone, "")
	st.Message = fmt.Sprintf("nfd-worker %s running in %s", workers, ns)
	return st, nil
}

// findWorker returns the NFD worker namespace and name. The reference cluster
// runs the NFD operator, which names the DaemonSet
// node-feature-discovery-worker in nfd-operator; the standalone chart uses
// nfd-worker. Check labels first, then the known names.
func (c *Component) findWorker(ctx context.Context) (namespace, name string) {
	list := &appsv1.DaemonSetList{}
	for _, selector := range []client.ListOption{
		client.MatchingLabels{"app.kubernetes.io/name": "node-feature-discovery", "app.kubernetes.io/component": "worker"},
		client.MatchingLabels{"app": "nfd-worker"},
	} {
		if err := c.Client.List(ctx, list, selector); err != nil {
			continue
		}
		for _, ds := range list.Items {
			if ds.Name == "node-feature-discovery-worker" || ds.Name == "nfd-worker" {
				return ds.Namespace, ds.Name
			}
		}
		list.Items = nil
	}

	for _, ns := range []string{"nfd-operator", "node-feature-discovery", "kube-system", "gpu-operator"} {
		for _, n := range []string{"node-feature-discovery-worker", "nfd-worker"} {
			ds := &appsv1.DaemonSet{}
			if err := c.Client.Get(ctx, client.ObjectKey{Name: n, Namespace: ns}, ds); err == nil {
				return ns, n
			}
		}
	}
	return "", ""
}
