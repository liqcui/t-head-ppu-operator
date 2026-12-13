package controller

import (
	"context"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
	"github.com/liqcui/t-head-gpu-operator/internal/component/deviceplugin"
	"github.com/liqcui/t-head-gpu-operator/internal/component/driver"
	exportercomponent "github.com/liqcui/t-head-gpu-operator/internal/component/exporter"
	"github.com/liqcui/t-head-gpu-operator/internal/component/labeler"
	"github.com/liqcui/t-head-gpu-operator/internal/component/metrics"
	"github.com/liqcui/t-head-gpu-operator/internal/component/nfd"
	"github.com/liqcui/t-head-gpu-operator/internal/component/topology"
	"github.com/liqcui/t-head-gpu-operator/internal/component/validator"
)

// buildComponents returns the components in reconciliation order.
//
// The order is the contract from docs/architecture/0004: nodeFeature must label
// nodes before driver can schedule, driver must publish gpu.ready before the
// device plugin can schedule, and the validator must run last because it
// depends on allocatable capacity existing.
func (r *PolicyReconciler) buildComponents(namespace string) []component.Component {
	return []component.Component{
		nfd.New(r.Client, namespace),
		driver.New(r.Client, namespace, r.AgentImage),
		deviceplugin.New(r.Client, namespace, r.AgentImage),
		labeler.New(r.Client, namespace, r.AgentImage),
		topology.New(r.Client),
		metrics.New(r.Client, namespace),
		exportercomponent.New(r.Client, namespace),
		validator.New(r.Client, namespace),
	}
}

// stateFor maps a component name to its CRD field.
//
// A switch is used instead of reflection deliberately: adding a component
// without adding a case is a compile-time-visible omission in review, and the
// mapping is the API surface.
func stateFor(p *v1alpha1.PPUClusterPolicy, name string) v1alpha1.ComponentState {
	switch name {
	case "nodeFeature":
		return p.Spec.NodeFeature.State
	case "driver":
		return p.Spec.Driver.State
	case "devicePlugin":
		return p.Spec.DevicePlugin.State
	case "labeler":
		return p.Spec.Labeler.State
	case "topology":
		return p.Spec.Topology.State
	case "metrics":
		return p.Spec.Metrics.State
	case "exporter":
		return p.Spec.Exporter.State
	case "validator":
		return p.Spec.Validator.State
	default:
		return ""
	}
}

// applyComponent runs one step of the state machine.
func (r *PolicyReconciler) applyComponent(
	ctx context.Context,
	policy *v1alpha1.PPUClusterPolicy,
	comp component.Component,
	statuses map[string]v1alpha1.ComponentStatus,
) v1alpha1.ComponentStatus {
	name := comp.Name()
	spec := stateFor(policy, name)

	// ignored: the operator is not the owner and must not touch anything.
	if component.IsIgnored(spec) {
		return component.ComponentStatusOf(name, v1alpha1.StateIgnored, "Ignored",
			"not managed by this operator")
	}

	// Render is needed for both disabled (to know what to delete) and enabled.
	objs, renderErr := comp.Render(ctx, policy)

	if component.IsDisabled(spec) {
		if renderErr != nil {
			// A component that cannot even render has nothing we can safely
			// delete; report it rather than pretending cleanup succeeded.
			return component.ComponentStatusOf(name, v1alpha1.StateError,
				v1alpha1.ReasonRenderFailed, renderErr.Error())
		}
		if err := component.Cleanup(ctx, r.Client, objs); err != nil {
			return component.ComponentStatusOf(name, v1alpha1.StateError,
				v1alpha1.ReasonApplyFailed, err.Error())
		}
		return component.ComponentStatusOf(name, v1alpha1.StateDisabled, "Disabled",
			"objects removed")
	}

	if renderErr != nil {
		return component.ComponentStatusOf(name, v1alpha1.StateError,
			v1alpha1.ReasonRenderFailed, renderErr.Error())
	}

	// Dependency gate. Blocked is a distinct state from NotReady so that the
	// first broken component is identifiable from the status list alone.
	for _, dep := range comp.DependsOn() {
		st, ok := statuses[dep]
		if !ok {
			continue
		}
		switch st.State {
		case v1alpha1.StateReady, v1alpha1.StateDisabled, v1alpha1.StateIgnored:
			// fine
		default:
			return component.ComponentStatusOf(name, v1alpha1.StateBlocked,
				v1alpha1.ReasonDependencyNotReady,
				dep+" is "+st.State+"; "+st.Reason)
		}
	}

	if err := component.Apply(ctx, r.Client, objs); err != nil {
		return component.ComponentStatusOf(name, v1alpha1.StateError,
			v1alpha1.ReasonApplyFailed, err.Error())
	}

	st, err := comp.Status(ctx, policy)
	if err != nil {
		return component.ComponentStatusOf(name, v1alpha1.StateError,
			"StatusFailed", err.Error())
	}
	st.Name = name
	return st
}

// dependentOf builds a reverse index so the status message can name the child
// that is waiting, not just the parent that failed.
func dependentOf(comps []component.Component, parent string) []string {
	var out []string
	for _, c := range comps {
		for _, d := range c.DependsOn() {
			if d == parent {
				out = append(out, c.Name())
			}
		}
	}
	return out
}
