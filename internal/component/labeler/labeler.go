// Package labeler manages the node-wide labelling DaemonSet.
//
// It runs everywhere, tolerates everything, and is the only writer of
// gpu.installed / gpu.count / gpu.product. That single-writer rule is what keeps
// the labels from flapping when other operators coexist.
package labeler

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
)

// Component is the labeler component.
type Component struct {
	Client    client.Client
	Namespace string
	Image     string
}

// New builds the component.
func New(c client.Client, namespace, image string) *Component {
	return &Component{Client: c, Namespace: namespace, Image: image}
}

// Name implements component.Component.
func (c *Component) Name() string { return "labeler" }

// DependsOn implements component.Component.
//
// No dependency: the labeler must be able to say installed=false on a node that
// never got any PPU support installed. Gating it behind the driver would make a
// broken driver produce "no labels at all" instead of "this node is not usable",
// which is strictly less information.
func (c *Component) DependsOn() []string { return nil }

// Render returns the labeler DaemonSet.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	args := []string{
		"--mode=labeler",
		"--label-prefix=" + component.LabelPrefix(p),
		"--facts-path=" + factsPath(p),
		"--scan-period=30s",
	}
	args = append(args, p.Spec.Labeler.Args...)

	ds := component.BuildDaemonSet(component.DaemonSetOpts{
		Name:      "ppu-node-labeler",
		Namespace: c.Namespace,
		Image:     component.ResolveImage(c.Image, p.Spec.Labeler.ComponentSpec),
		Args:      args,
		Component: "labeler",
		ServiceAccount: component.AgentServiceAccount,
		// Every node, including tainted ones: the whole point is to write
		// installed=false where there is no card.
		Tolerations: component.AllTolerations(),
		HostPaths: []component.HostPath{
			{Path: "/dev", ReadOnly: true},
			{Path: "/sys", ReadOnly: true},
			{Path: "/proc", ReadOnly: true},
			{Path: "/etc/ppu", ReadOnly: true, Create: true},
		},
	})
	return []client.Object{ds}, nil
}

// Status observes the labeler DaemonSet.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	return component.ObserveDaemonSet(ctx, c.Client, "ppu-node-labeler", c.Namespace)
}

func factsPath(p *v1alpha1.PPUClusterPolicy) string {
	if p.Spec.Labeler.FactsPath != "" {
		return p.Spec.Labeler.FactsPath
	}
	return "/etc/ppu/node-facts.json"
}
