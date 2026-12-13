package validator

import (
	"context"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

func TestRenderJobIdentityAndTTL(t *testing.T) {
	p := &v1alpha1.PPUClusterPolicy{Spec: v1alpha1.PPUClusterPolicySpec{
		DevicePlugin: v1alpha1.DevicePluginSpec{ResourceName: "alibabacloud.com/ppu"},
		Validator: v1alpha1.ValidatorSpec{
			ComponentSpec: v1alpha1.ComponentSpec{Version: "v1", Args: []string{"--x"}},
		},
		Common: v1alpha1.CommonSpec{
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m")},
				Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")},
			},
		},
	}}
	c := New(nil, "thead-operator")
	objs, err := c.Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	job := objs[0].(*batchv1.Job)
	if job.Spec.TTLSecondsAfterFinished == nil || *job.Spec.TTLSecondsAfterFinished != 3600 {
		t.Errorf("ttl = %v", job.Spec.TTLSecondsAfterFinished)
	}
	if job.Spec.Template.Spec.Affinity == nil ||
		job.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Key != "ppu.alibabacloud.com/gpu.ready" {
		t.Error("validator must gate on gpu.ready")
	}
	limits := job.Spec.Template.Spec.Containers[0].Resources.Limits
	q, ok := limits[corev1.ResourceName("alibabacloud.com/ppu")]
	if !ok || q.Value() != 1 {
		t.Errorf("limits = %v", limits)
	}

	// A different version must create a different Job name.
	p.Spec.Validator.Version = "v2"
	objs2, _ := c.Render(context.Background(), p)
	if objs2[0].GetName() == job.Name {
		t.Error("version change must produce a new Job name")
	}
}
