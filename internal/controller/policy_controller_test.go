package controller

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

func TestAggregatePhases(t *testing.T) {
	cases := []struct {
		name   string
		in     []v1alpha1.ComponentStatus
		phase  string
		reason string
	}{
		{"ready", []v1alpha1.ComponentStatus{
			{Name: "driver", State: v1alpha1.StateReady},
			{Name: "devicePlugin", State: v1alpha1.StateReady},
		}, PhaseReady, v1alpha1.ReasonNone},
		{"disabled counts as fine", []v1alpha1.ComponentStatus{
			{Name: "driver", State: v1alpha1.StateDisabled},
		}, PhaseReady, v1alpha1.ReasonNone},
		{"not ready", []v1alpha1.ComponentStatus{
			{Name: "driver", State: v1alpha1.StateNotReady, Reason: "DriverMissing"},
		}, PhaseNotReady, v1alpha1.ReasonComponentNotReady},
		{"error wins", []v1alpha1.ComponentStatus{
			{Name: "driver", State: v1alpha1.StateReady},
			{Name: "devicePlugin", State: v1alpha1.StateError, Message: "boom"},
		}, PhaseError, v1alpha1.ReasonComponentError},
		{"empty", nil, PhasePending, "NoComponents"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			phase, reason, _ := aggregate(c.in)
			if phase != c.phase || reason != c.reason {
				t.Errorf("aggregate = (%s,%s), want (%s,%s)", phase, reason, c.phase, c.reason)
			}
		})
	}
}

func TestSameComponentIgnoresTimestamp(t *testing.T) {
	a := v1alpha1.ComponentStatus{Name: "driver", State: v1alpha1.StateReady, UpdatedAt: metav1.Now()}
	b := a
	b.UpdatedAt = metav1.Now()
	if !sameComponent(a, b) {
		t.Error("sameComponent should ignore UpdatedAt")
	}
	b.State = v1alpha1.StateError
	if sameComponent(a, b) {
		t.Error("sameComponent must detect state changes")
	}
}
