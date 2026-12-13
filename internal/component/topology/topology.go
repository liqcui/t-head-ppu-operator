// Package topology is a component without objects.
//
// The topology reporter runs inside the agent; this component exists so that
// operators can see, per policy, whether every PPU node actually carried a
// topology annotation. A component with an empty Render and a real Status is
// unusual but honest: the CRD needs a switch for it, and "did it work" must be
// answerable without reading logs.
package topology

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
	topologypkg "github.com/liqcui/t-head-gpu-operator/internal/topology"
)

// Component is the topology component.
type Component struct {
	Client client.Client
}

// New builds the component.
func New(c client.Client) *Component { return &Component{Client: c} }

// Name implements component.Component.
func (c *Component) Name() string { return "topology" }

// DependsOn implements component.Component.
func (c *Component) DependsOn() []string { return []string{"devicePlugin"} }

// Render returns nothing: the work happens inside the agent.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	return nil, nil
}

// Status verifies every PPU node has a topology annotation.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	key := topologypkg.AnnotationKey(component.LabelPrefix(p))

	nodes := &corev1.NodeList{}
	if err := c.Client.List(ctx, nodes); err != nil {
		return v1alpha1.ComponentStatus{}, err
	}

	ppuNodes, annotated := 0, 0
	for _, n := range nodes.Items {
		if n.Labels[component.LabelPrefix(p)+"gpu.installed"] != "true" {
			continue
		}
		ppuNodes++
		if _, ok := n.Annotations[key]; ok {
			annotated++
		}
	}

	if ppuNodes == 0 {
		return component.ComponentStatusOf(c.Name(), v1alpha1.StateNotReady, v1alpha1.ReasonNoPPUNode,
			"no node with gpu.installed=true yet"), nil
	}
	if annotated < ppuNodes {
		return component.ComponentStatusOf(c.Name(), v1alpha1.StateNotReady, "AnnotationMissing",
			fmt.Sprintf("%d/%d PPU nodes annotated", annotated, ppuNodes)), nil
	}
	return component.ComponentStatusOf(c.Name(), v1alpha1.StateReady, v1alpha1.ReasonNone,
		fmt.Sprintf("%d node(s) annotated", annotated)), nil
}
