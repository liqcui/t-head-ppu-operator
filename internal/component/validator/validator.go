// Package validator manages the post-deploy validation Job.
//
// The Job requests one real PPU and asserts that the container sees the card
// nodes plus both shared control nodes. That is the only check that proves the
// whole chain (KMD -> device plugin -> kubelet -> CRI -> container) works; the
// driver watchdog only proves the host side.
package validator

import (
	"context"
	"fmt"
	"hash/fnv"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
)

// DefaultTestImage is deliberately tiny. It must be available in the offline
// registry; override with spec.validator.testImage when it is not.
const DefaultTestImage = "busybox:1.36"

// Component is the validator component.
type Component struct {
	Client    client.Client
	Namespace string
}

// New builds the component.
func New(c client.Client, namespace string) *Component {
	return &Component{Client: c, Namespace: namespace}
}

// Name implements component.Component.
func (c *Component) Name() string { return "validator" }

// DependsOn implements component.Component.
func (c *Component) DependsOn() []string { return []string{"devicePlugin", "labeler"} }

// Render returns the validation Job.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	image := p.Spec.Validator.TestImage
	if image == "" {
		image = DefaultTestImage
	}
	resourceName := p.Spec.DevicePlugin.ResourceName
	if resourceName == "" {
		resourceName = component.DefaultResourceName
	}

	// The script checks the per-card node, both shared nodes, and that at least
	// one card is visible. `test -c` verifies it is a character device, not just
	// that the path exists — a plain file with the right name would pass a naive
	// `ls` and fail the first ioctl.
	script := `set -e
echo "visible devices:"; ls -l /dev/alixpu* || true
test -c /dev/alixpu
test -c /dev/alixpu_ctl
ls /dev/alixpu_ppu* >/dev/null
echo "PPU validation passed"`

	job := component.BuildJob(component.JobOpts{
		Name:         jobName(image, resourceName),
		Namespace:    c.Namespace,
		Image:        image,
		Command:      []string{"/bin/sh", "-c"},
		Args:         []string{script},
		Component:    "validator",
		ResourceName: resourceName,
		Count:        1,
		BackoffLimit: 1,
		// The job must not be scheduled before cards are allocatable; the label
		// chain again.
		NodeSelector: map[string]string{
			component.LabelPrefix(p) + "gpu.ready": "true",
		},
		ActiveDeadlineSeconds: 300,
	})
	return []client.Object{job}, nil
}

// Status observes the Job.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	image := p.Spec.Validator.TestImage
	if image == "" {
		image = DefaultTestImage
	}
	resourceName := p.Spec.DevicePlugin.ResourceName
	if resourceName == "" {
		resourceName = component.DefaultResourceName
	}
	return component.ObserveJob(ctx, c.Client, jobName(image, resourceName), c.Namespace)
}

// jobName is stable per (image, resource) pair so that a version bump creates a
// new Job (Jobs are immutable) while an unchanged policy does not.
func jobName(image, resourceName string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(image + "|" + resourceName))
	return fmt.Sprintf("ppu-validator-%08x", h.Sum32())
}
