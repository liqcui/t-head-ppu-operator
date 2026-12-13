package component

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

// daemonSetReplicaFailure is the DaemonSet condition type set when a pod
// template fails to be created. apps/v1 exports the Deployment and ReplicaSet
// equivalents but not this one, so define it locally instead of comparing
// against a magic string at the call site.
const daemonSetReplicaFailure appsv1.DaemonSetConditionType = "ReplicaFailure"

// ObserveDaemonSet converts a DaemonSet's live state into a component status.
//
// Two rules that naive implementations get wrong:
//
//  1. desired == 0 is NOT ready. A component whose nodeSelector matches nothing
//     is blocked upstream; reporting Ready would hide a broken dependency chain.
//  2. observedGeneration must match metadata.generation, otherwise a rolling
//     update that has not started still looks Ready because old pods are.
func ObserveDaemonSet(ctx context.Context, c client.Client, name, namespace string) (v1alpha1.ComponentStatus, error) {
	ds := &appsv1.DaemonSet{}
	if err := c.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, ds); err != nil {
		if apierrors.IsNotFound(err) {
			return ComponentStatusOf(name, v1alpha1.StateNotReady, "NotFound",
				fmt.Sprintf("DaemonSet %s/%s does not exist", namespace, name)), nil
		}
		return v1alpha1.ComponentStatus{}, err
	}

	st := ComponentStatusOf(name, v1alpha1.StateNotReady, v1alpha1.ReasonAwaitingFirstRollout, "")
	st.Ready = ds.Status.NumberReady
	st.Desired = ds.Status.DesiredNumberScheduled
	st.Version = imageTag(ds.Spec.Template.Spec.Containers)

	if ds.Status.ObservedGeneration < ds.Generation {
		st.Reason = v1alpha1.ReasonAwaitingFirstRollout
		st.Message = fmt.Sprintf("observedGeneration %d < generation %d", ds.Status.ObservedGeneration, ds.Generation)
		return st, nil
	}

	if ds.Status.DesiredNumberScheduled == 0 {
		st.Reason = v1alpha1.ReasonNoPPUNode
		st.Message = "nodeSelector matches no node; check the upstream label chain"
		return st, nil
	}

	if ds.Status.NumberReady == ds.Status.DesiredNumberScheduled {
		st.State = v1alpha1.StateReady
		st.Reason = v1alpha1.ReasonNone
		return st, nil
	}

	st.Reason = "PodsNotReady"
	st.Message = fmt.Sprintf("%d/%d pods ready", ds.Status.NumberReady, ds.Status.DesiredNumberScheduled)

	for _, c := range ds.Status.Conditions {
		if c.Type == daemonSetReplicaFailure && c.Status == corev1.ConditionTrue {
			st.Reason = v1alpha1.ReasonImagePullFailed
			st.Message = c.Message
		}
	}
	return st, nil
}

// ObserveJob reports a Job as Ready only after it succeeds.
func ObserveJob(ctx context.Context, c client.Client, name, namespace string) (v1alpha1.ComponentStatus, error) {
	job := &batchv1.Job{}
	if err := c.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, job); err != nil {
		if apierrors.IsNotFound(err) {
			return ComponentStatusOf(name, v1alpha1.StateNotReady, "NotFound",
				fmt.Sprintf("Job %s/%s does not exist", namespace, name)), nil
		}
		return v1alpha1.ComponentStatus{}, err
	}

	st := ComponentStatusOf(name, v1alpha1.StateNotReady, "", "")
	st.Ready = job.Status.Succeeded
	st.Desired = 1

	if job.Status.Succeeded > 0 {
		st.State = v1alpha1.StateReady
		st.Reason = v1alpha1.ReasonValidationSucceeded
		return st, nil
	}

	backoff := int32(1)
	if job.Spec.BackoffLimit != nil {
		backoff = *job.Spec.BackoffLimit
	}
	if job.Status.Failed > backoff {
		st.State = v1alpha1.StateError
		st.Reason = v1alpha1.ReasonValidationFailed
		st.Message = fmt.Sprintf("job failed %d time(s); logs: kubectl -n %s logs job/%s", job.Status.Failed, namespace, name)
		return st, nil
	}

	st.Reason = "JobRunning"
	st.Message = fmt.Sprintf("succeeded=%d failed=%d", job.Status.Succeeded, job.Status.Failed)
	return st, nil
}

// ObserveObjectExists is used by components whose objects are inert (Service,
// ConfigMap) and whose readiness cannot be expressed as replicas.
func ObserveObjectExists(ctx context.Context, c client.Client, obj client.Object, name, namespace string) (v1alpha1.ComponentStatus, error) {
	if err := c.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return ComponentStatusOf(name, v1alpha1.StateNotReady, "NotFound", "object does not exist"), nil
		}
		return v1alpha1.ComponentStatus{}, err
	}
	return ComponentStatusOf(name, v1alpha1.StateReady, v1alpha1.ReasonNone, ""), nil
}

// imageTag extracts a human-readable version from the first container image.
func imageTag(containers []corev1.Container) string {
	if len(containers) == 0 {
		return ""
	}
	img := containers[0].Image
	for i := len(img) - 1; i >= 0; i-- {
		if img[i] == ':' {
			return img[i+1:]
		}
		if img[i] == '/' {
			break
		}
	}
	return img
}
