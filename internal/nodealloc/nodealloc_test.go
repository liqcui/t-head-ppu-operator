package nodealloc

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func podWithPPU(name, node string, phase corev1.PodPhase, containers, initContainers int64) *corev1.Pod {
	mk := func(n int64) []corev1.Container {
		out := make([]corev1.Container, 0, n)
		for i := int64(0); i < n; i++ {
			out = append(out, corev1.Container{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceName("alibabacloud.com/ppu"): *resource.NewQuantity(1, resource.DecimalSI),
					},
				},
			})
		}
		return out
	}
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
		Spec:       corev1.PodSpec{NodeName: node, Containers: mk(containers)},
		Status:     corev1.PodStatus{Phase: phase},
	}
	if initContainers > 0 {
		p.Spec.InitContainers = []corev1.Container{{
			Name: "init",
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceName("alibabacloud.com/ppu"): *resource.NewQuantity(initContainers, resource.DecimalSI),
				},
			},
		}}
	}
	return p
}

func TestAllocatedPPUs(t *testing.T) {
	client := fake.NewSimpleClientset(
		podWithPPU("running", "node-a", corev1.PodRunning, 1, 0),
		podWithPPU("succeeded", "node-a", corev1.PodSucceeded, 1, 0),
		podWithPPU("init-only", "node-a", corev1.PodRunning, 0, 2),
		podWithPPU("other-node", "node-b", corev1.PodRunning, 3, 0),
	)
	got, err := AllocatedPPUs(context.Background(), client, "node-a", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != 3 { // running 1 + init max 2; succeeded skipped
		t.Errorf("AllocatedPPUs = %d, want 3", got)
	}
}
