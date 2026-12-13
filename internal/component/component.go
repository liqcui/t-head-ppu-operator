// Package component defines the contract every reconcilable piece of the PPU
// stack implements, plus the object builders those components share.
//
// The interface is deliberately narrow: Render returns the objects the
// component wants to exist; the controller decides how to apply them. That
// single choke point is what makes dry-run, audit and cleanup uniform.
package component

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

// FieldManager identifies this operator in server-side apply. Every apply and
// every cleanup uses the same value, otherwise ownership tracking breaks and a
// component can no longer clean up what it created.
const FieldManager = "t-head-gpu-operator"

// ManagedByLabel marks every object the operator owns. Cleanup refuses to delete
// objects without it — that is the guard against deleting a third-party
// DaemonSet that happens to share a name.
const (
	ManagedByLabel = "app.kubernetes.io/managed-by"
	ComponentLabel = "app.kubernetes.io/component"
	PartOfLabel    = "app.kubernetes.io/part-of"
	PartOfValue    = "t-head-gpu-operator"
)

// Component is one declarative unit of the stack.
type Component interface {
	// Name is the CRD field name and the status key: driver, devicePlugin, ...
	Name() string
	// DependsOn lists components that must be Ready before this one is applied.
	DependsOn() []string
	// Render returns the desired object set. Returning an empty slice is valid
	// for components whose work happens inside the agent process.
	Render(ctx context.Context, policy *v1alpha1.PPUClusterPolicy) ([]client.Object, error)
	// Status observes the live cluster. It must read from the API server, not
	// from a cache, so that a status update reflects reality at that moment.
	Status(ctx context.Context, policy *v1alpha1.PPUClusterPolicy) (v1alpha1.ComponentStatus, error)
}

// Helper predicates shared by the component implementations and the controller.

// IsEnabled treats an empty state as enabled: a minimal policy must still be a
// complete one.
func IsEnabled(s v1alpha1.ComponentState) bool {
	return s == "" || s == v1alpha1.ComponentEnabled
}

// IsIgnored reports whether the operator must not touch the component at all.
func IsIgnored(s v1alpha1.ComponentState) bool { return s == v1alpha1.ComponentIgnored }

// IsDisabled reports whether the operator must delete the component's objects.
func IsDisabled(s v1alpha1.ComponentState) bool { return s == v1alpha1.ComponentDisabled }
