// Package driver validates the host KMD; it does not install it.
//
// This is the biggest architectural difference from the NVIDIA and ROCm
// operators, and it is deliberate. Their containerised driver installers assume
// the operator owns the driver version matrix. In an offline CubeStack cluster
// the driver, firmware and SDK arrive together in the install image, bound to a
// specific kernel. Two driver owners means a version drift nobody can attribute.
//
// So this component runs a privileged-but-harmless watchdog that publishes
// gpu.ready and the PPUReady node condition. mode=managed exists in the API for
// architectures that really need it, but this build refuses to pretend: it
// returns an explicit error rather than silently doing nothing.
package driver

import (
	"context"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
)

// Component is the driver component.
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
func (c *Component) Name() string { return "driver" }

// DependsOn implements component.Component.
func (c *Component) DependsOn() []string { return []string{"nodeFeature"} }

// Render returns the driver watchdog DaemonSet.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	if p.Spec.Driver.Mode == "managed" {
		return nil, fmt.Errorf("driver: mode=managed is not implemented; " +
			"the KMD must come from the provisioning image (see docs/decisions/0002)")
	}

	args := []string{
		"--mode=driver",
		"--label-prefix=" + component.LabelPrefix(p),
		"--facts-path=" + factsPath(p),
		"--scan-period=20s",
	}
	if p.Spec.Driver.MinVersion != "" {
		args = append(args, "--min-driver-version="+p.Spec.Driver.MinVersion)
	}
	if p.Spec.DevicePlugin.SDKPath != "" {
		args = append(args, "--sdk-path="+sdkBinaryPath(p.Spec.DevicePlugin.SDKPath))
	}
	args = append(args, p.Spec.Driver.Args...)

	ds := component.BuildDaemonSet(component.DaemonSetOpts{
		Name:      "ppu-driver-check",
		Namespace: c.Namespace,
		Image:     component.ResolveImage(c.Image, p.Spec.Driver.ComponentSpec),
		Args:      args,
		Component: "driver",
		// Only nodes that actually have PPU hardware. This is the first link of
		// the label chain: no device label, no driver pod, no gpu.ready.
		NodeSelector: map[string]string{
			component.LabelPrefix(p) + "device": "true",
		},
		ServiceAccount:    component.AgentServiceAccount,
		PriorityClassName: "system-node-critical",
		HostPaths: []component.HostPath{
			{Path: "/sys", ReadOnly: true},
			{Path: "/proc", ReadOnly: true},
			{Path: "/dev", ReadOnly: true},
			{Path: "/etc/ppu", ReadOnly: true},
		},
	})
	return []client.Object{ds}, nil
}

// Status observes the watchdog DaemonSet.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	st, err := component.ObserveDaemonSet(ctx, c.Client, "ppu-driver-check", c.Namespace)
	if err != nil {
		return st, err
	}
	// A watchdog with nothing to watch is not ready; it is blocked upstream.
	if st.State == v1alpha1.StateNotReady && st.Reason == v1alpha1.ReasonNoPPUNode {
		st.State = v1alpha1.StateBlocked
		st.Reason = v1alpha1.ReasonDependencyNotReady
		st.Message = "no node carries " + component.LabelPrefix(p) + "device=true; check nodeFeature status"
	}
	return st, nil
}

func factsPath(p *v1alpha1.PPUClusterPolicy) string {
	if p.Spec.Labeler.FactsPath != "" {
		return p.Spec.Labeler.FactsPath
	}
	return "/etc/ppu/node-facts.json"
}

func sdkBinaryPath(mount string) string {
	return mount + "/bin/ppu-smi"
}
