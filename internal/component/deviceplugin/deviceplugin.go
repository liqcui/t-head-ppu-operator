// Package deviceplugin manages the DaemonSet that reports alibabacloud.com/ppu.
//
// It also owns the duplicate-owner guard: refusing to start next to the ACK
// plugin is better than both advertising the same resource and letting the
// scheduler believe the node has twice the cards it does.
package deviceplugin

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
)

// Component is the devicePlugin component.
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
func (c *Component) Name() string { return "devicePlugin" }

// DependsOn implements component.Component.
func (c *Component) DependsOn() []string { return []string{"driver"} }

// Render returns the agent DaemonSet in all-in-one mode.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	resourceName := p.Spec.DevicePlugin.ResourceName
	if resourceName == "" {
		resourceName = component.DefaultResourceName
	}

	args := []string{
		"--mode=all",
		"--resource-name=" + resourceName,
		"--label-prefix=" + component.LabelPrefix(p),
		"--metrics-addr=:9402",
		"--facts-path=" + factsPath(p),
		"--scan-period=5s",
	}
	if p.Spec.Driver.MinVersion != "" {
		args = append(args, "--min-driver-version="+p.Spec.Driver.MinVersion)
	}
	if p.Spec.DevicePlugin.SDKPath != "" {
		args = append(args, "--sdk-path="+p.Spec.DevicePlugin.SDKPath+"/bin/ppu-smi")
	}
	for _, e := range p.Spec.DevicePlugin.AllocateEnv {
		args = append(args, "--allocate-env="+e)
	}
	args = append(args, p.Spec.DevicePlugin.Args...)

	hostPaths := []component.HostPath{
		{Path: "/dev"},
		{Path: "/var/lib/kubelet/device-plugins", Create: true},
		{Path: "/sys", ReadOnly: true},
		{Path: "/proc", ReadOnly: true},
		{Path: "/etc/ppu", ReadOnly: true},
	}
	if p.Spec.DevicePlugin.SDKPath != "" {
		// Only mounted when asked for: a scratch image cannot exec ppu-smi
		// without the SDK's shared libraries, and mounting hundreds of MB by
		// default defeats the point of a small agent.
		hostPaths = append(hostPaths, component.HostPath{Path: p.Spec.DevicePlugin.SDKPath, ReadOnly: true})
	}

	selector := map[string]string{component.LabelPrefix(p) + "gpu.ready": "true"}
	if !component.IsEnabled(p.Spec.Driver.State) {
		// If the driver component is not managing readiness, fall back to the
		// hardware-presence label so a pre-validated host can still serve.
		selector = map[string]string{component.LabelPrefix(p) + "device": "true"}
	}

	ds := component.BuildDaemonSet(component.DaemonSetOpts{
		Name:      "ppu-agent",
		Namespace: c.Namespace,
		Image:     component.ResolveImage(c.Image, p.Spec.DevicePlugin.ComponentSpec),
		Args:      args,
		Component: "devicePlugin",
		NodeSelector: selector,
		ServiceAccount: component.AgentServiceAccount,
		PriorityClassName: "system-node-critical",
		HostPaths: hostPaths,
		Ports: []corev1.ContainerPort{{
			Name:          "metrics",
			ContainerPort: component.DefaultMetricsPort,
			Protocol:      corev1.ProtocolTCP,
		}},
		Annotations: map[string]string{
			"prometheus.io/scrape": "true",
			"prometheus.io/port":   "9402",
		},
	})
	return []client.Object{ds}, nil
}

// Status reports readiness, but first checks for a competing resource owner.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	if owner, err := c.competingOwner(ctx); err != nil {
		return v1alpha1.ComponentStatus{}, err
	} else if owner != "" {
		return component.ComponentStatusOf(c.Name(), v1alpha1.StateError, v1alpha1.ReasonDuplicateResource,
			"another device plugin ("+owner+") already reports this resource; scale it down before enabling this component"), nil
	}
	return component.ObserveDaemonSet(ctx, c.Client, "ppu-agent", c.Namespace)
}

// competingOwner finds a non-operator-owned DaemonSet that also reports the PPU
// resource. Only the well-known names are checked: enumerating every DS's
// resource requests would need pod-template inspection for little gain.
func (c *Component) competingOwner(ctx context.Context) (string, error) {
	list := &appsv1.DaemonSetList{}
	if err := c.Client.List(ctx, list); err != nil {
		if apierrors.IsForbidden(err) {
			// RBAC may legitimately exclude reading other namespaces; treat it
			// as "cannot verify" and let the apply-time guard in the agent
			// handle it rather than blocking the whole component.
			return "", nil
		}
		return "", err
	}

	for _, ds := range list.Items {
		if ds.Labels[component.ManagedByLabel] == component.FieldManager {
			continue
		}
		switch ds.Name {
		case "ack-ppu-device-plugin", "ppu-device-plugin":
			return ds.Namespace + "/" + ds.Name, nil
		}
	}
	return "", nil
}

func factsPath(p *v1alpha1.PPUClusterPolicy) string {
	if p.Spec.Labeler.FactsPath != "" {
		return p.Spec.Labeler.FactsPath
	}
	return "/etc/ppu/node-facts.json"
}
