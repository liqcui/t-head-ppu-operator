package component

import (
	"context"
	"fmt"
	"sort"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

// HostPath is one hostPath mount. Using a struct instead of raw corev1.Volume
// keeps the component files readable: they only ever need path/readOnly/type.
type HostPath struct {
	Path     string
	ReadOnly bool
	// Create makes the mount DirectoryOrCreate, needed for the kubelet plugin
	// socket directory which may not exist on minimal images.
	Create bool
	// File marks the mount as a single file rather than a directory.
	File bool
}

func (h HostPath) volumeName(i int) string { return fmt.Sprintf("host-%d", i) }

// DaemonSetOpts is the union of everything the seven components need. A shared
// options struct is not premature generality here: the alternative is seven
// near-identical 80-line builders that drift apart on the next security patch.
type DaemonSetOpts struct {
	Name           string
	Namespace      string
	Image          string
	Args           []string
	Env            map[string]string
	NodeSelector   map[string]string
	Tolerations    []corev1.Toleration
	HostPaths      []HostPath
	ServiceAccount string
	Component      string
	// Ports is used by the exporter sidecar/container.
	Ports []corev1.ContainerPort
	// Privileged is required by the driver-check component on some kernels.
	Privileged bool
	// PriorityClassName keeps device plugins ahead of ordinary workloads.
	PriorityClassName string
	// Annotations are copied to the pod template (e.g. prometheus scrape).
	Annotations map[string]string
}

// BuildDaemonSet assembles a DaemonSet with the operator's house style:
// read-only root, no privilege escalation, all capabilities dropped, host
// paths mounted read-only unless explicitly writable.
func BuildDaemonSet(opts DaemonSetOpts) *appsv1.DaemonSet {
	labels := map[string]string{
		ManagedByLabel: FieldManager,
		PartOfLabel:    PartOfValue,
		ComponentLabel: opts.Component,
		"app":          opts.Name,
	}
	selector := map[string]string{"app": opts.Name}

	volumes := make([]corev1.Volume, 0, len(opts.HostPaths))
	mounts := make([]corev1.VolumeMount, 0, len(opts.HostPaths))
	for i, hp := range opts.HostPaths {
		name := hp.volumeName(i)
		hostPathType := corev1.HostPathDirectory
		if hp.Create {
			hostPathType = corev1.HostPathDirectoryOrCreate
		}
		if hp.File {
			hostPathType = corev1.HostPathFile
		}
		volumes = append(volumes, corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{
				Path: hp.Path,
				Type: &hostPathType,
			}},
		})
		mounts = append(mounts, corev1.VolumeMount{
			Name:      name,
			MountPath: hp.Path,
			ReadOnly:  hp.ReadOnly,
		})
	}

	env := make([]corev1.EnvVar, 0, len(opts.Env)+1)
	// NODE_NAME via the downward API: agents need it to patch their own Node.
	env = append(env, corev1.EnvVar{
		Name: "NODE_NAME",
		ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "spec.nodeName"},
		},
	})
	keys := make([]string, 0, len(opts.Env))
	for k := range opts.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, corev1.EnvVar{Name: k, Value: opts.Env[k]})
	}

	privileged := opts.Privileged
	sc := &corev1.SecurityContext{
		// Escalation stays off even for the privileged driver-check pod: it runs
		// as root already via privileged, and allowing escalation would let a
		// compromised process gain capabilities we never granted.
		AllowPrivilegeEscalation: boolPtr(false),
		Privileged:               boolPtr(privileged),
		ReadOnlyRootFilesystem:   boolPtr(true),
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
	}
	if privileged {
		sc.Capabilities = &corev1.Capabilities{Add: []corev1.Capability{"SYS_ADMIN"}}
	}

	maxUnavailable := intstr.FromInt32(1)

	return &appsv1.DaemonSet{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "DaemonSet"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      opts.Name,
			Namespace: opts.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: selector},
			UpdateStrategy: appsv1.DaemonSetUpdateStrategy{
				Type: appsv1.RollingUpdateDaemonSetStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDaemonSet{
					MaxUnavailable: &maxUnavailable,
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      mergeLabels(labels, selector),
					Annotations: opts.Annotations,
				},
				Spec: corev1.PodSpec{
					ServiceAccountName: opts.ServiceAccount,
					PriorityClassName:  opts.PriorityClassName,
					NodeSelector:       opts.NodeSelector,
					Tolerations:        opts.Tolerations,
					HostNetwork:        false,
					Containers: []corev1.Container{{
						Name:            "agent",
						Image:           opts.Image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Args:            opts.Args,
						Env:             env,
						Ports:           opts.Ports,
						VolumeMounts:    mounts,
						SecurityContext: sc,
					}},
					Volumes: volumes,
				},
			},
		},
	}
}

// JobOpts describes a one-shot validation Job.
type JobOpts struct {
	Name           string
	Namespace      string
	Image          string
	Command        []string
	Args           []string
	Env            map[string]string
	NodeSelector   map[string]string
	Tolerations    []corev1.Toleration
	ServiceAccount string
	Component      string
	// ResourceName and Count request GPUs, which is the whole point of the
	// post-deploy validator: it proves allocation works end to end.
	ResourceName string
	Count        int64
	BackoffLimit int32
	ActiveDeadlineSeconds int64
}

// BuildJob assembles the validator Job.
func BuildJob(opts JobOpts) *batchv1.Job {
	labels := map[string]string{
		ManagedByLabel: FieldManager,
		PartOfLabel:    PartOfValue,
		ComponentLabel: opts.Component,
		"app":          opts.Name,
	}
	backoff := opts.BackoffLimit
	if backoff == 0 {
		backoff = 1
	}
	deadline := opts.ActiveDeadlineSeconds
	if deadline == 0 {
		deadline = 300
	}

	env := make([]corev1.EnvVar, 0, len(opts.Env))
	keys := make([]string, 0, len(opts.Env))
	for k := range opts.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, corev1.EnvVar{Name: k, Value: opts.Env[k]})
	}

	resources := corev1.ResourceRequirements{}
	if opts.ResourceName != "" && opts.Count > 0 {
		resources.Limits = corev1.ResourceList{
			corev1.ResourceName(opts.ResourceName): *resourceQuantity(opts.Count),
		}
	}

	return &batchv1.Job{
		TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      opts.Name,
			Namespace: opts.Namespace,
			Labels:    labels,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:          &backoff,
			ActiveDeadlineSeconds: &deadline,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:      corev1.RestartPolicyNever,
					ServiceAccountName: opts.ServiceAccount,
					NodeSelector:       opts.NodeSelector,
					Tolerations:        opts.Tolerations,
					Containers: []corev1.Container{{
						Name:            "validator",
						Image:           opts.Image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         opts.Command,
						Args:            opts.Args,
						Env:             env,
						Resources:       resources,
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: boolPtr(false),
							ReadOnlyRootFilesystem:   boolPtr(true),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}
}

// BuildService is used by the metrics component.
func BuildService(name, namespace, componentName string, port int32, selector map[string]string) *corev1.Service {
	return &corev1.Service{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				ManagedByLabel: FieldManager,
				PartOfLabel:    PartOfValue,
				ComponentLabel: componentName,
				"app":          name,
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: selector,
			Ports: []corev1.ServicePort{{
				Name:       "metrics",
				Port:       port,
				TargetPort: intstr.FromInt32(port),
				Protocol:   corev1.ProtocolTCP,
			}},
		},
	}
}

// BuildConfigMap is used by the nodeFeature component for the NFD worker config.
func BuildConfigMap(name, namespace, componentName string, data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				ManagedByLabel: FieldManager,
				PartOfLabel:    PartOfValue,
				ComponentLabel: componentName,
			},
		},
		Data: data,
	}
}

// Apply performs server-side apply for every object.
//
// Typed objects are converted to unstructured first so that a single code path
// handles both typed builders and raw YAML/CR objects (NodeFeatureRule).
func Apply(ctx context.Context, c client.Client, objs []client.Object) error {
	for _, obj := range objs {
		u, err := toUnstructured(obj)
		if err != nil {
			return fmt.Errorf("convert %T: %w", obj, err)
		}
		if err := c.Patch(ctx, u, client.Apply, client.FieldOwner(FieldManager), client.ForceOwnership); err != nil {
			return fmt.Errorf("apply %s/%s: %w", u.GetKind(), u.GetName(), err)
		}
	}
	return nil
}

// Cleanup deletes the given objects, but only those this operator owns.
//
// The ownership check is not paranoia: a user may have set
// spec.devicePlugin.state=disabled while an ACK plugin with the same name runs
// in the namespace. Deleting it would take down their GPU stack.
func Cleanup(ctx context.Context, c client.Client, objs []client.Object) error {
	for _, obj := range objs {
		live, err := toUnstructured(obj)
		if err != nil {
			return err
		}
		if err := c.Get(ctx, client.ObjectKeyFromObject(obj), live); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return err
		}
		if live.GetLabels()[ManagedByLabel] != FieldManager {
			continue
		}
		policy := metav1.DeletePropagationBackground
		if err := c.Delete(ctx, live, &client.DeleteOptions{PropagationPolicy: &policy}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete %s/%s: %w", live.GetKind(), live.GetName(), err)
		}
	}
	return nil
}

func toUnstructured(obj client.Object) (*unstructured.Unstructured, error) {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		return u, nil
	}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, err
	}
	u := &unstructured.Unstructured{Object: m}
	if u.GetAPIVersion() == "" || u.GetKind() == "" {
		return nil, fmt.Errorf("object is missing apiVersion/kind")
	}
	return u, nil
}

func mergeLabels(a, b map[string]string) map[string]string {
	out := make(map[string]string, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func boolPtr(b bool) *bool { return &b }

func resourceQuantity(n int64) *resource.Quantity {
	q := resource.MustParse(fmt.Sprintf("%d", n))
	return &q
}

// ComponentStatusOf builds a status record with the current time filled in.
func ComponentStatusOf(name, state, reason, message string) v1alpha1.ComponentStatus {
	return v1alpha1.ComponentStatus{
		Name:      name,
		State:     state,
		Reason:    reason,
		Message:   message,
		UpdatedAt: metav1.Now(),
	}
}
