// Package driver validates the host KMD and, in auto/managed mode, installs it
// from a privileged container.
//
// Two ownership models are supported:
//
//	host    pre-installed driver (default): validate /sys/module/alixpu and
//	        publish gpu.ready; never load, unload or replace the KMD.
//	auto    install only when /sys/module/alixpu is absent; if the host
//	        already has a driver, reuse it. Idempotent and recommended for
//	        mixed fleets.
//	managed same as auto, but the installer is always rendered; it still
//	        skips when the module is already loaded.
//
// The installer is a privileged DaemonSet. It first looks for a vendor
// installer at /opt/ppu-driver/install.sh, then falls back to
// modprobe/insmod of the three required modules from the host /lib/modules.
// This covers the reference image layout; other vendors can override
// spec.driver.managedImage/installCommand/installArgs.
package driver

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
)

const (
	watchdogName  = "ppu-driver-check"
	installerName = "ppu-driver-installer"

	// DefaultManagedImage is a small image with a shell and insmod. Override
	// with spec.driver.managedImage to use a vendor installer image.
	DefaultManagedImage = "harbor.isuanova.com/t-head/ppu/busybox:1.36"

	// defaultInstallScript runs on the host namespaces. It is deliberately
	// idempotent: an already-loaded driver is left untouched (pre-install
	// path). A vendor installer, if mounted, runs before the generic
	// modprobe/insmod fallback.
	defaultInstallScript = `set -e
if [ -r /sys/module/alixpu/version ]; then
  echo "PPU driver already loaded: $(cat /sys/module/alixpu/version)"
  exec sleep 2147483647
fi
if [ -x /opt/ppu-driver/install.sh ]; then
  /opt/ppu-driver/install.sh
fi
K="$(uname -r)"
for m in alipci alixpu alixpu_peermem; do
  if [ -e "/sys/module/$m" ]; then
    continue
  fi
  if command -v modprobe >/dev/null 2>&1; then
    modprobe "$m"
  else
    mod="$(find "/lib/modules/$K" -name "$m.ko*" 2>/dev/null | head -n 1)"
    if [ -z "$mod" ]; then
      echo "kernel module $m not found under /lib/modules/$K" >&2
      exit 1
    fi
    insmod "$mod"
  fi
done
if [ ! -r /sys/module/alixpu/version ]; then
  echo "PPU driver install failed: alixpu module not loaded" >&2
  exit 1
fi
echo "PPU driver installed: $(cat /sys/module/alixpu/version)"
exec sleep 2147483647
`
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

// Render returns the installer (auto/managed) and the watchdog DaemonSets.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	objs := make([]client.Object, 0, 2)
	if mode := p.Spec.Driver.Mode; mode == "auto" || mode == "managed" {
		objs = append(objs, c.installer(p))
	}
	objs = append(objs, c.watchdog(p))
	return objs, nil
}

// watchdog publishes gpu.ready and the PPUReady condition. It never installs.
func (c *Component) watchdog(p *v1alpha1.PPUClusterPolicy) *appsv1.DaemonSet {
	args := []string{
		"--mode=driver",
		"--label-prefix=" + component.LabelPrefix(p),
		"--facts-path=" + factsPath(p),
		"--proc-root=/host/proc",
		"--scan-period=20s",
	}
	if p.Spec.Driver.MinVersion != "" {
		args = append(args, "--min-driver-version="+p.Spec.Driver.MinVersion)
	}
	if p.Spec.DevicePlugin.SDKPath != "" {
		args = append(args, "--sdk-path="+p.Spec.DevicePlugin.SDKPath)
	}
	if p.Spec.DevicePlugin.SDKLibPath != "" {
		args = append(args, "--sdk-lib-path="+p.Spec.DevicePlugin.SDKLibPath)
	}
	args = append(args, p.Spec.Driver.Args...)

	ds := component.BuildDaemonSet(component.DaemonSetOpts{
		Name:      watchdogName,
		Namespace: c.Namespace,
		Image:     component.ResolveImage(c.Image, p.Spec.Driver.ComponentSpec),
		Args:      args,
		Component: "driver",
		// Only nodes that actually have PPU hardware. OR the labels written by
		// this operator, the CubeStack installer and stock NFD; a single
		// nodeSelector cannot express that and picking one breaks on clusters
		// that already run a different NFD rule.
		NodeAffinity:      component.PPUNodeAffinity(component.LabelPrefix(p)),
		ServiceAccount:    component.AgentServiceAccount,
		PriorityClassName: "system-node-critical",
		HostPaths: []component.HostPath{
			{Path: "/sys", ReadOnly: true},
			{Path: "/proc/driver/alixpu", MountPath: "/host/proc/driver/alixpu", ReadOnly: true},
			{Path: "/dev", ReadOnly: true},
			// /etc/ppu is optional: the facts file is produced by the
			// provisioning image and may be absent. DirectoryOrCreate keeps the
			// pod schedulable on such nodes instead of failing hostPath checks.
			{Path: "/etc/ppu", ReadOnly: true, Create: true},
		},
	})
	component.ApplyCommon(ds, p.Spec.Common)
	return ds
}

// installer loads the KMD when the host has none. It is privileged, has the
// host module tree mounted, and exits only after /sys/module/alixpu/version
// exists; otherwise it CrashLoops with a clear log.
func (c *Component) installer(p *v1alpha1.PPUClusterPolicy) *appsv1.DaemonSet {
	image := p.Spec.Driver.ManagedImage
	if image == "" {
		image = DefaultManagedImage
	}
	command := p.Spec.Driver.InstallCommand
	args := p.Spec.Driver.InstallArgs
	if len(command) == 0 {
		command = []string{"/bin/sh", "-c"}
		if len(args) == 0 {
			args = []string{defaultInstallScript}
		}
	}

	ds := component.BuildDaemonSet(component.DaemonSetOpts{
		Name:      installerName,
		Namespace: c.Namespace,
		Image:     image,
		Command:   command,
		Args:      args,
		Component: "driver",
		// The installer must run on every PPU node, including nodes whose
		// driver is not loaded yet (NFD presence labels are independent of KMD).
		NodeAffinity:      component.PPUNodeAffinity(component.LabelPrefix(p)),
		ServiceAccount:    component.AgentServiceAccount,
		PriorityClassName: "system-node-critical",
		Privileged:        true,
		WritableRootFS:    true,
		Tolerations:       component.AllTolerations(),
		HostPaths: []component.HostPath{
			// Module tree and firmware: modprobe/insmod read these; vendor
			// installers may write them.
			{Path: "/lib/modules"},
			{Path: "/lib/firmware"},
			{Path: "/usr/src", Create: true},
			{Path: "/var/lib/dkms", Create: true},
			{Path: "/etc"},
			{Path: "/dev"},
			{Path: "/sys"},
			{Path: "/proc", ReadOnly: true},
			// Optional vendor installer directory; created empty when absent.
			{Path: "/opt/ppu-driver", Create: true},
		},
	})
	component.ApplyCommon(ds, p.Spec.Common)
	return ds
}

// Status observes the installer (auto/managed) and the watchdog.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	if mode := p.Spec.Driver.Mode; mode == "auto" || mode == "managed" {
		inst, err := component.ObserveDaemonSet(ctx, c.Client, installerName, c.Namespace)
		if err != nil {
			return inst, err
		}
		if inst.State != v1alpha1.StateReady {
			if inst.State == v1alpha1.StateNotReady && inst.Reason == v1alpha1.ReasonNoPPUNode {
				inst.State = v1alpha1.StateBlocked
				inst.Reason = v1alpha1.ReasonDependencyNotReady
				inst.Message = "no node carries " + component.LabelPrefix(p) + "device=true; check nodeFeature status"
			} else {
				inst.Reason = v1alpha1.ReasonDriverInstallerNotReady
				if inst.Message == "" {
					inst.Message = "driver installer is " + inst.State
				}
			}
			inst.Name = c.Name()
			return inst, nil
		}
	}

	st, err := component.ObserveDaemonSet(ctx, c.Client, watchdogName, c.Namespace)
	if err != nil {
		return st, err
	}
	// A watchdog with nothing to watch is not ready; it is blocked upstream.
	if st.State == v1alpha1.StateNotReady && st.Reason == v1alpha1.ReasonNoPPUNode {
		st.State = v1alpha1.StateBlocked
		st.Reason = v1alpha1.ReasonDependencyNotReady
		st.Message = "no node carries " + component.LabelPrefix(p) + "device=true; check nodeFeature status"
	}
	st.Name = c.Name()
	return st, nil
}

func factsPath(p *v1alpha1.PPUClusterPolicy) string {
	if p.Spec.Labeler.FactsPath != "" {
		return p.Spec.Labeler.FactsPath
	}
	return "/etc/ppu/node-facts.json"
}
