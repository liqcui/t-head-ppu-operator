// Package validator manages the post-deploy validation Job.
//
// The Job requests one real PPU and asserts that the container sees the card
// nodes plus both shared control nodes. That is the only check that proves the
// whole chain (KMD -> device plugin -> kubelet -> CRI -> container) works; the
// driver watchdog only proves the host side.
package validator

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
)

// DefaultTestImage is deliberately tiny. It is mirrored into the t-head Harbor
// project so the offline installer has it; override with
// spec.validator.testImage when a different registry is used.
const DefaultTestImage = "harbor.isuanova.com/t-head/ppu/busybox:1.36"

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
	return []client.Object{c.buildJob(p)}, nil
}

// buildJob renders the Job and names it after a hash of its spec. Jobs are
// immutable, so any change (image, args, resources, tolerations) must produce
// a new name; otherwise the operator gets "field is immutable" forever after a
// policy update.
func (c *Component) buildJob(p *v1alpha1.PPUClusterPolicy) *batchv1.Job {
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
		Name:         "ppu-validator",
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
		NodeAffinity: component.LabelNodeAffinity(component.LabelPrefix(p)+"gpu.ready", "true"),
		// The job must not run forever if the node never becomes ready.
		ActiveDeadlineSeconds: 300,
		// Keep the pod for an hour so failures are inspectable, then let the
		// Job controller garbage-collect it. Without this every version bump
		// leaves a Completed/Failed Job behind forever.
		TTLSecondsAfterFinished: 3600,
	})
	component.ApplyCommonJob(job, p.Spec.Common)

	// Version/args are not part of the container command, but they are part of
	// the identity: expose them as annotations so a policy change reruns the
	// validation (and the hash below changes).
	if job.Spec.Template.Annotations == nil {
		job.Spec.Template.Annotations = map[string]string{}
	}
	job.Spec.Template.Annotations["ppu.alibabacloud.com/validator-version"] = p.Spec.Validator.Version
	job.Spec.Template.Annotations["ppu.alibabacloud.com/validator-args"] = strings.Join(p.Spec.Validator.Args, " ")

	job.Name = jobName(job)
	return job
}

// Status observes the Job.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	return component.ObserveJob(ctx, c.Client, c.buildJob(p).Name, c.Namespace)
}

// jobName hashes the rendered Job spec so any change creates a new Job.
func jobName(job *batchv1.Job) string {
	b, _ := json.Marshal(job.Spec)
	h := fnv.New32a()
	_, _ = h.Write(b)
	return fmt.Sprintf("ppu-validator-%08x", h.Sum32())
}
