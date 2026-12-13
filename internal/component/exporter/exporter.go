// Package exporter manages the optional official PPU exporter DaemonSet.
//
// The agent already serves a lightweight DCGM-compatible exporter on :9402.
// This component reuses the official AI Stack/DCGM exporter image and exposes
// its richer metric set on :9400, matching the standalone ppu-exporter that
// the reference cluster ships. Both can run; scrape whichever you need.
package exporter

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
)

const (
	// DefaultImage is the official PPU/DCGM exporter used by the reference
	// cluster. Override spec.exporter.image to pin a different build.
	DefaultImage = "harbor.isuanova.com/t-head/acs/gpu-prometheus-exporter-ppu:ppu-v4.5.3-1.12.16-4.8.2.1-2-0a7d2d1c-aliyun"
	// DefaultPort matches the standalone ppu-exporter.
	DefaultPort int32 = 9400
	// DefaultMetricsConfig is the AI Stack/ACK whitelist inside the image.
	DefaultMetricsConfig = "/etc/dcgm-exporter/ack-used-dcp-metrics.csv"
	// DefaultRuntimeSocket lets the official exporter map pods to devices.
	DefaultRuntimeSocket = "/run/containerd/containerd.sock"

	daemonSetName = "ppu-exporter"
	serviceName   = "ppu-exporter"
)

// Component is the exporter component.
type Component struct {
	Client    client.Client
	Namespace string
}

// New builds the component.
func New(c client.Client, namespace string) *Component {
	return &Component{Client: c, Namespace: namespace}
}

// Name implements component.Component.
func (c *Component) Name() string { return "exporter" }

// DependsOn implements component.Component.
func (c *Component) DependsOn() []string { return []string{"devicePlugin"} }

// Render returns the exporter DaemonSet and its metrics Service.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	port := p.Spec.Exporter.Port
	if port == 0 {
		port = DefaultPort
	}
	image := component.ResolveImage(DefaultImage, p.Spec.Exporter.ComponentSpec)

	metricsConfig := p.Spec.Exporter.MetricsConfig
	if metricsConfig == "" {
		metricsConfig = DefaultMetricsConfig
	}

	// The official entrypoint expects PPU_SDK and libdcgm.so.4. The symlink is
	// what the standalone ppu-exporter DaemonSet does on the reference image.
	script := fmt.Sprintf(`set -e
export PPU_SDK=/opt/PPU_SDK
export LD_LIBRARY_PATH=/opt/PPU_SDK/ppu-smi/lib:/opt/PPU_SDK/targets/x86_64-linux/lib:${LD_LIBRARY_PATH}
if [ -e /usr/lib/x86_64-linux-gnu/libdcgm.so.3 ]; then
  ln -sf /usr/lib/x86_64-linux-gnu/libdcgm.so.3 /usr/lib/x86_64-linux-gnu/libdcgm.so.4
fi
exec /usr/local/dcgm/ppu-amperf-exporter-entrypoint.sh -f %s
`, metricsConfig)

	hostPaths := []component.HostPath{
		{Path: "/opt/PPU_SDK", ReadOnly: true},
		{Path: "/dev"},
		{Path: "/sys", ReadOnly: true},
	}
	if p.Spec.Exporter.PodResources {
		hostPaths = append(hostPaths, component.HostPath{
			Path:     "/var/lib/kubelet/pod-resources",
			ReadOnly: true,
			Create:   true,
		})
		runtimeSocket := p.Spec.Exporter.RuntimeSocket
		if runtimeSocket == "" {
			runtimeSocket = DefaultRuntimeSocket
		}
		if runtimeSocket != "-" {
			hostPaths = append(hostPaths, component.HostPath{
				Path:      runtimeSocket,
				MountPath: runtimeSocket,
				ReadOnly:  false,
				Socket:    true,
			})
			// The official exporter probes /run/containerd.sock as well as
			// /run/containerd/containerd.sock; mount the same socket under
			// both names when using the default containerd layout.
			if runtimeSocket == DefaultRuntimeSocket {
				hostPaths = append(hostPaths, component.HostPath{
					Path:      runtimeSocket,
					MountPath: "/run/containerd.sock",
					ReadOnly:  false,
					Socket:    true,
				})
			}
		}
	}

	ds := component.BuildDaemonSet(component.DaemonSetOpts{
		Name:      daemonSetName,
		Namespace: c.Namespace,
		Image:     image,
		Command:   []string{"/bin/sh", "-c"},
		Args:      []string{script},
		Component: "exporter",
		// The exporter needs the host devices and the SDK; it runs on every
		// PPU node, including nodes whose driver is pre-installed.
		NodeAffinity:      component.PPUNodeAffinity(component.LabelPrefix(p)),
		ServiceAccount:    component.AgentServiceAccount,
		PriorityClassName: "system-node-critical",
		Privileged:        true,
		WritableRootFS:    true,
		Tolerations:       component.AllTolerations(),
		Ports: []corev1.ContainerPort{{
			Name:          "metrics",
			ContainerPort: port,
			Protocol:      corev1.ProtocolTCP,
		}},
		HostPaths: hostPaths,
		Annotations: map[string]string{
			"prometheus.io/scrape": "true",
			"prometheus.io/port":   fmt.Sprintf("%d", port),
		},
	})
	component.ApplyCommon(ds, p.Spec.Common)

	svc := component.BuildService(serviceName, c.Namespace, "exporter", port, map[string]string{
		"app": daemonSetName,
	})
	return []client.Object{ds, svc}, nil
}

// Status observes the exporter DaemonSet.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	st, err := component.ObserveDaemonSet(ctx, c.Client, daemonSetName, c.Namespace)
	if err != nil {
		return st, err
	}
	if st.State == v1alpha1.StateNotReady && st.Reason == v1alpha1.ReasonNoPPUNode {
		st.State = v1alpha1.StateBlocked
		st.Reason = v1alpha1.ReasonDependencyNotReady
		st.Message = "no node carries " + component.LabelPrefix(p) + "device=true; check nodeFeature status"
	}
	st.Name = c.Name()
	return st, nil
}
