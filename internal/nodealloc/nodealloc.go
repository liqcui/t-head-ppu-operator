// Package nodealloc counts PPU cards requested by Pods bound to a node.
//
// Kubernetes' node.status.allocatable is the node's total schedulable
// capacity; the scheduler tracks allocations separately. This helper mirrors
// that accounting so the labeler and the exporter can publish live
// allocated/free values.
package nodealloc

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

// AllocatedPPUs sums the effective PPU limits of non-terminal Pods bound to
// nodeName. Init containers use max(sum(containers), max(initContainers)),
// matching how the scheduler computes a Pod's effective request.
func AllocatedPPUs(ctx context.Context, client kubernetes.Interface, nodeName, resourceName string) (int, error) {
	if resourceName == "" {
		resourceName = ppu.DefaultResourceName
	}
	pods, err := client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		FieldSelector: "spec.nodeName=" + nodeName,
	})
	if err != nil {
		return 0, err
	}

	total := 0
	for _, pod := range pods.Items {
		if pod.Spec.NodeName != nodeName {
			continue
		}
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		sum := 0
		for _, c := range pod.Spec.Containers {
			if q, ok := c.Resources.Limits[corev1.ResourceName(resourceName)]; ok {
				sum += int(q.Value())
			}
		}
		initMax := 0
		for _, c := range pod.Spec.InitContainers {
			if q, ok := c.Resources.Limits[corev1.ResourceName(resourceName)]; ok {
				if v := int(q.Value()); v > initMax {
					initMax = v
				}
			}
		}
		if initMax > sum {
			sum = initMax
		}
		total += sum
	}
	return total, nil
}
