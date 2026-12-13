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
// No dependency: the labeler is scheduled by the PPU-presence labels, and it
// must still run when the driver is broken (to report gpu.installed=false on a
// PPU node whose cards are not usable).
func (c *Component) DependsOn() []string { return nil }

// Render returns the labeler DaemonSet.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	args := []string{
		"--mode=labeler",
		"--label-prefix=" + component.LabelPrefix(p),
		"--resource-name=" + resourceName(p),
		"--facts-path=" + factsPath(p),
		"--proc-root=/host/proc",
		"--scan-period=30s",
	}
	args = append(args, p.Spec.Labeler.Args...)
	if p.Spec.DevicePlugin.SDKPath != "" {
		args = append(args, "--sdk-path="+p.Spec.DevicePlugin.SDKPath)
	}
	if p.Spec.DevicePlugin.SDKLibPath != "" {
		args = append(args, "--sdk-lib-path="+p.Spec.DevicePlugin.SDKLibPath)
	}

	hostPaths := []component.HostPath{
		{Path: "/dev", ReadOnly: true},
		{Path: "/sys", ReadOnly: true},
		{Path: "/proc/driver/alixpu", MountPath: "/host/proc/driver/alixpu", ReadOnly: true},
		{Path: "/etc/ppu", ReadOnly: true, Create: true},
	}
	// The labeler needs ppu-smi to derive gpu.memory (and health-aware counts).
	// The SDK is mounted only when configured; without it the labeler still
	// writes installed/count/product from procfs.
	if p.Spec.DevicePlugin.SDKPath != "" {
		hostPaths = append(hostPaths, component.HostPath{Path: p.Spec.DevicePlugin.SDKPath, ReadOnly: true})
	}

	ds := component.BuildDaemonSet(component.DaemonSetOpts{
		Name:           "ppu-node-labeler",
		Namespace:      c.Namespace,
		Image:          component.ResolveImage(c.Image, p.Spec.Labeler.ComponentSpec),
		Args:           args,
		Component:      "labeler",
		ServiceAccount: component.AgentServiceAccount,
		// Run only on nodes that carry a PPU. Non-PPU nodes simply have no
		// gpu.installed label; selectors use gpu.installed=true and do not
		// need an explicit false.
		NodeAffinity: component.PPUNodeAffinity(component.LabelPrefix(p)),
		// Tolerate every taint on PPU nodes (control-plane, dedicated, ...).
		Tolerations: component.AllTolerations(),
		HostPaths:   hostPaths,
	})
	component.ApplyCommon(ds, p.Spec.Common)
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

func resourceName(p *v1alpha1.PPUClusterPolicy) string {
	if p.Spec.DevicePlugin.ResourceName != "" {
		return p.Spec.DevicePlugin.ResourceName
	}
	return component.DefaultResourceName
}
