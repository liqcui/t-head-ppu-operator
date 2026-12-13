// Package metrics manages the metrics Service in front of the agent's exporter.
//
// There is no DaemonSet here: the exporter runs inside the agent process (see
// docs/decisions/0003). This component therefore only owns the Service, which
// is why its status is "object exists" rather than replica counts.
package metrics

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
)

// Component is the metrics component.
type Component struct {
	Client    client.Client
	Namespace string
}

// New builds the component.
func New(c client.Client, namespace string) *Component {
	return &Component{Client: c, Namespace: namespace}
}

// Name implements component.Component.
func (c *Component) Name() string { return "metrics" }

// DependsOn implements component.Component.
func (c *Component) DependsOn() []string { return []string{"devicePlugin"} }

// Render returns the metrics Service.
func (c *Component) Render(ctx context.Context, p *v1alpha1.PPUClusterPolicy) ([]client.Object, error) {
	port := p.Spec.Metrics.Port
	if port == 0 {
		port = component.DefaultMetricsPort
	}
	svc := component.BuildService("ppu-metrics", c.Namespace, "metrics", port, map[string]string{
		"app": "ppu-agent",
	})
	return []client.Object{svc}, nil
}

// Status checks the Service exists.
func (c *Component) Status(ctx context.Context, p *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error) {
	svc := &corev1.Service{}
	return component.ObserveObjectExists(ctx, c.Client, svc, "ppu-metrics", c.Namespace)
}
