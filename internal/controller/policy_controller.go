package controller

import (
	"context"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/component"
)

// Phases of the aggregate status. Kept as plain strings to match the CRD's
// printcolumn and to stay readable in `kubectl get`.
const (
	PhasePending  = "Pending"
	PhaseNotReady = "NotReady"
	PhaseReady    = "Ready"
	PhaseError    = "Error"
)

// RequeuePeriod drives drift detection: if somebody deletes a DaemonSet by hand,
// the operator notices within this window without needing an informer on every
// child object.
const RequeuePeriod = 30 * time.Second

// PolicyReconciler reconciles PPUClusterPolicy.
//
// +kubebuilder:rbac:groups=ppu.example.com,resources=ppuclusterpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ppu.example.com,resources=ppuclusterpolicies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=apps,resources=daemonsets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services;configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=nfd.k8s-sigs.io,resources=nodefeaturerules,verbs=get;list;watch;create;update;patch;delete
type PolicyReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder

	// Namespace is the fallback install namespace when the policy omits one.
	Namespace string
	// AgentImage is the default image for every agent-backed component.
	AgentImage string
	// NFDImage is reserved for a future NFD-owning mode; currently unused
	// because the operator manages NFD configuration, not NFD itself.
	NFDImage string
	// Version is the operator's build version, reported in conditions.
	Version string
}

// Reconcile drives the policy towards its desired component states.
func (r *PolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)

	policy := &v1alpha1.PPUClusterPolicy{}
	if err := r.Get(ctx, req.NamespacedName, policy); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Singleton guard: two policies would fight over the same DaemonSets.
	if policy.Name != "cluster" {
		r.Recorder.Event(policy, corev1.EventTypeWarning, "InvalidPolicyName",
			"the only supported PPUClusterPolicy name is \"cluster\"")
		return ctrl.Result{}, nil
	}

	namespace := component.TargetNamespace(policy, r.Namespace)
	comps := r.buildComponents(namespace)

	statuses := make(map[string]v1alpha1.ComponentStatus, len(comps))
	ordered := make([]v1alpha1.ComponentStatus, 0, len(comps))

	for _, comp := range comps {
		st := r.applyComponent(ctx, policy, comp, statuses)
		statuses[comp.Name()] = st
		ordered = append(ordered, st)
		if st.State == v1alpha1.StateError {
			log.Info("component error", "component", comp.Name(), "reason", st.Reason, "message", st.Message)
		}
	}

	nodes, err := summarizeNodes(ctx, r.Client, component.LabelPrefix(policy))
	if err != nil {
		log.Error(err, "summarizing nodes")
	}

	prevPhase := policy.Status.Phase
	phase, reason, message := aggregate(ordered)

	policy.Status.ObservedGeneration = policy.Generation
	policy.Status.Phase = phase
	policy.Status.Components = ordered
	policy.Status.Nodes = nodes
	policy.Status.LastReconcileTime = metav1.Now()

	condStatus := metav1.ConditionFalse
	if phase == PhaseReady {
		condStatus = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&policy.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             condStatus,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: policy.Generation,
	})

	if err := r.Status().Update(ctx, policy); err != nil {
		// A conflict means another writer updated status; requeue will retry
		// with fresh data, which is cheaper and safer than a retry loop here.
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, err
	}

	if prevPhase != phase {
		eventType := corev1.EventTypeNormal
		if phase == PhaseError || phase == PhaseNotReady {
			eventType = corev1.EventTypeWarning
		}
		r.Recorder.Event(policy, eventType, "PhaseChanged",
			"phase changed from "+emptyAs(prevPhase, "none")+" to "+phase+": "+message)
		log.Info("phase changed", "from", prevPhase, "to", phase, "reason", reason)
	}

	return ctrl.Result{RequeueAfter: RequeuePeriod}, nil
}

// aggregate applies the phase precedence documented in 0004:
// Error > NotReady > Ready, with Pending when nothing has been observed yet.
func aggregate(statuses []v1alpha1.ComponentStatus) (phase, reason, message string) {
	if len(statuses) == 0 {
		return PhasePending, "NoComponents", "no components configured"
	}

	allReady := true
	for _, st := range statuses {
		switch st.State {
		case v1alpha1.StateError:
			return PhaseError, st.Name + "Error", st.Name + ": " + st.Message
		case v1alpha1.StateReady, v1alpha1.StateDisabled, v1alpha1.StateIgnored:
			// counted below
		default:
			allReady = false
			reason = v1alpha1.ReasonComponentNotReady
			message = st.Name + " is " + st.State
			if st.Reason != "" {
				message += " (" + st.Reason + ")"
			}
		}
	}

	if allReady {
		return PhaseReady, string(v1alpha1.ReasonNone), "all enabled components ready"
	}
	return PhaseNotReady, defaultString(reason, v1alpha1.ReasonComponentNotReady), message
}

// summarizeNodes counts PPU nodes and total cards from node labels.
//
// This is a read of labels written by the agent, not an independent probe:
// duplicating discovery in the manager would create a second source of truth and
// eventually disagree with the labeler.
func summarizeNodes(ctx context.Context, c client.Client, prefix string) (v1alpha1.NodeSummary, error) {
	nodes := &corev1.NodeList{}
	if err := c.List(ctx, nodes); err != nil {
		return v1alpha1.NodeSummary{}, err
	}

	var sum v1alpha1.NodeSummary
	sum.Total = int32(len(nodes.Items))
	for _, n := range nodes.Items {
		if n.Labels[prefix+"gpu.installed"] == "true" {
			sum.Installed++
		}
		if n.Labels[prefix+"gpu.ready"] == "true" {
			sum.Ready++
		}
		if v, err := strconv.Atoi(n.Labels[prefix+"gpu.count"]); err == nil {
			sum.Devices += int32(v)
		}
	}
	return sum, nil
}

// SetupWithManager registers the controller. Only the policy object is watched;
// child objects are discovered by periodic requeue to keep RBAC and watch count
// small.
func (r *PolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.PPUClusterPolicy{}).
		Named("ppuclusterpolicy").
		Complete(r)
}

func defaultString(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func emptyAs(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
