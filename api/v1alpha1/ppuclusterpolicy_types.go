package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ComponentState is the user-facing toggle for one component.
//
// The distinction between Disabled and Ignored is load bearing:
//
//	Disabled -> the operator owns the objects and will delete them.
//	Ignored  -> the operator does not own them and will neither apply nor delete.
//
// Using Ignored for "I do not want this" leaves orphaned DaemonSets behind;
// using Disabled for "something else manages this" deletes someone else's work.
type ComponentState string

const (
	// ComponentEnabled means the operator reconciles the component.
	ComponentEnabled ComponentState = "enabled"
	// ComponentDisabled means the operator removes the component's objects.
	ComponentDisabled ComponentState = "disabled"
	// ComponentIgnored means the operator leaves the component alone entirely.
	ComponentIgnored ComponentState = "ignored"
)

// ComponentStatus.States reported by the controller. These are observed states,
// not desired ones, and are a closed set so that alerting rules can match them.
const (
	StateReady    = "Ready"
	StateNotReady = "NotReady"
	StateBlocked  = "Blocked"
	StateDisabled = "Disabled"
	StateIgnored  = "Ignored"
	StateError    = "Error"
)

// Reason values are a closed vocabulary. Never put free text here; free text
// belongs in Message. Alerting and dashboards match on Reason.
const (
	ReasonNone                    = "None"
	ReasonDependencyNotReady      = "DependencyNotReady"
	ReasonDriverMissing           = "DriverMissing"
	ReasonDriverVersionTooOld     = "DriverVersionTooOld"
	ReasonDriverInstallerNotReady = "DriverInstallerNotReady"
	ReasonDeviceCountMismatch     = "DeviceCountMismatch"
	ReasonPluginNotRegistered     = "PluginNotRegistered"
	ReasonSharedControlMissing    = "SharedControlNodeMissing"
	ReasonDuplicateResource       = "DuplicateResourceOwner"
	ReasonImagePullFailed         = "ImagePullFailed"
	ReasonRenderFailed            = "RenderFailed"
	ReasonApplyFailed             = "ApplyFailed"
	ReasonValidationFailed        = "ValidationFailed"
	ReasonValidationSucceeded     = "ValidationSucceeded"
	ReasonAwaitingFirstRollout    = "AwaitingFirstRollout"
	ReasonNoPPUNode               = "NoPPUNode"
	ReasonComponentNotReady       = "ComponentNotReady"
	ReasonComponentError          = "ComponentError"
	ReasonPodsNotReady            = "PodsNotReady"
	ReasonNotFound                = "NotFound"
	ReasonStatusFailed            = "StatusFailed"
)

// ComponentSpec is the common shape shared by every component. Keeping one
// struct instead of seven near-identical ones means a new knob (tolerations,
// nodeSelector override, resource requests) is added once.
type ComponentSpec struct {
	// State toggles the component. Empty defaults to enabled for components
	// that are enabled in the default policy, so a minimal policy is still
	// a complete one.
	// +kubebuilder:validation:Enum=enabled;disabled;ignored
	// +optional
	State ComponentState `json:"state,omitempty"`

	// Image overrides the component image. Empty means "use the operator's
	// built-in default", which is the same image the operator itself runs.
	// +optional
	Image string `json:"image,omitempty"`

	// Version overrides the image tag. Kept separate from Image so that a
	// version-only bump does not require repeating the registry path.
	// +optional
	Version string `json:"version,omitempty"`

	// Args are appended to the component's default arguments. Appending (not
	// replacing) keeps the operator's own flags authoritative.
	// +optional
	Args []string `json:"args,omitempty"`

	// Env is injected into the component container.
	// +optional
	Env map[string]string `json:"env,omitempty"`
}

// NodeFeatureSpec configures NFD and the PPU detection rule.
type NodeFeatureSpec struct {
	ComponentSpec `json:",inline"`

	// DeviceClassWhitelist widens NFD's PCI class filter. The PPU class
	// (0x0302) is not in NFD's default whitelist, so without this the
	// pci.device feature never reports PPU devices.
	// +optional
	DeviceClassWhitelist []string `json:"deviceClassWhitelist,omitempty"`

	// ReuseExisting tells the operator to use an already installed NFD
	// (nfd-worker / nfd-master) instead of installing its own copy. Only the
	// NodeFeatureRule is applied in that case.
	// +optional
	ReuseExisting bool `json:"reuseExisting,omitempty"`
}

// DriverSpec configures the driver component.
type DriverSpec struct {
	ComponentSpec `json:",inline"`

	// Mode is "host" (default), "managed", or "auto".
	//
	// host    -> validate that the KMD provided by the install image is
	//            present and healthy; never load, unload or upgrade it.
	// managed -> install the KMD in a privileged DaemonSet.
	// auto    -> install only when /sys/module/alixpu is absent; if the host
	//            already has a driver, reuse it (pre-install path).
	//
	// "auto" is the recommended mode for mixed fleets: it is idempotent and
	// never replaces a working host driver.
	// +kubebuilder:validation:Enum=host;managed;auto
	// +optional
	Mode string `json:"mode,omitempty"`

	// MinVersion is the minimum acceptable KMD version, taken from
	// /sys/module/alixpu/version. Empty disables the version check.
	// +optional
	MinVersion string `json:"minVersion,omitempty"`

	// ManagedImage is the privileged installer image used only when
	// Mode=managed or Mode=auto and the host has no driver. It must contain
	// modprobe/insmod or a vendor installer at /opt/ppu-driver/install.sh.
	// +optional
	ManagedImage string `json:"managedImage,omitempty"`

	// InstallCommand overrides the installer entrypoint. Defaults to
	// ["/bin/sh","-c",<built-in script>].
	// +optional
	InstallCommand []string `json:"installCommand,omitempty"`

	// InstallArgs are passed to InstallCommand (or used as the script when
	// InstallCommand is empty).
	// +optional
	InstallArgs []string `json:"installArgs,omitempty"`
}

// DevicePluginSpec configures the device plugin component.
type DevicePluginSpec struct {
	ComponentSpec `json:",inline"`

	// ResourceName is the extended resource reported to kubelet. It defaults
	// to alibabacloud.com/ppu so existing manifests keep working. Changing it
	// is discouraged: the whole point is to match the ACK plugin and the
	// official scheduler action.
	// +optional
	ResourceName string `json:"resourceName,omitempty"`

	// AllocateEnv injects environment variables at Allocate time, e.g.
	// "PPU_VISIBLE_DEVICES={INDICES}". {INDICES} and {UUIDS} are expanded by
	// the device plugin. Repeatable.
	// +optional
	AllocateEnv []string `json:"allocateEnv,omitempty"`

	// SDKPath mounts the host PPU SDK into the agent container so that
	// ppu-smi based health probing works. Empty means no SDK mount, which is
	// the recommended default: device nodes are the only source of truth.
	// +optional
	SDKPath string `json:"sdkPath,omitempty"`

	// SDKLibPath is prepended to LD_LIBRARY_PATH for ppu-smi. Empty
	// auto-derives from SDKPath (the SDK's ppu-smi/lib and targets/*/lib).
	// +optional
	SDKLibPath string `json:"sdkLibPath,omitempty"`
}

// LabelerSpec configures node labelling.
//
// The labeler runs only on nodes that carry a PPU (it is scheduled by
// PPUNodeAffinity, not by a plain "everywhere" DaemonSet). Nodes without a PPU
// therefore have no gpu.installed label at all, and selectors use
// gpu.installed=true rather than testing for an explicit false.
//
// gpu.installed=false is still written on PPU nodes whose driver is broken:
// that is what distinguishes "has cards but unusable" from "no cards".
type LabelerSpec struct {
	ComponentSpec `json:",inline"`

	// LabelPrefix is prepended to gpu.installed, gpu.count, ... .
	// +optional
	LabelPrefix string `json:"labelPrefix,omitempty"`

	// FactsPath points at an optional JSON file with static node facts
	// (product, family, memory, driver), generated by the provisioning image.
	// Missing file is not an error.
	// +optional
	FactsPath string `json:"factsPath,omitempty"`
}

// MetricsSpec configures the DCGM-compatible exporter.
type MetricsSpec struct {
	ComponentSpec `json:",inline"`

	// Port is the /metrics port exposed by the agent.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port int32 `json:"port,omitempty"`

	// Config is an optional host path to a CSV whitelist for the built-in
	// exporter. The first column is the metric family; '#' starts a comment.
	// Empty exposes all families.
	// +optional
	Config string `json:"config,omitempty"`
}

// ExporterSpec configures the optional official PPU exporter DaemonSet
// (DCGM/AI Stack compatible). It is separate from the lightweight exporter
// embedded in the agent: use one or both depending on the metrics you need.
type ExporterSpec struct {
	ComponentSpec `json:",inline"`

	// Port is the metrics port exposed by the exporter. Defaults to 9400,
	// which matches the official ppu-exporter.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port int32 `json:"port,omitempty"`

	// MetricsConfig is the DCGM metrics CSV path inside the image. Empty uses
	// the official image default.
	// +optional
	MetricsConfig string `json:"metricsConfig,omitempty"`

	// PodResources mounts /var/lib/kubelet/pod-resources so the exporter can
	// add pod/namespace labels where the image supports it.
	// +optional
	PodResources bool `json:"podResources,omitempty"`

	// RuntimeSocket is the container runtime socket mounted when
	// PodResources is true. Defaults to /run/containerd/containerd.sock.
	// Set to "-" to skip the socket mount.
	// +optional
	RuntimeSocket string `json:"runtimeSocket,omitempty"`
}

// TopologySpec configures NUMA/PCIe topology annotation. There is no
// DaemonSet of its own: topology runs inside the same agent process as the
// device plugin, because both need the same discovery snapshot.
type TopologySpec struct {
	ComponentSpec `json:",inline"`
}

// ValidatorSpec configures the post-deploy validation Job.
type ValidatorSpec struct {
	ComponentSpec `json:",inline"`

	// TestImage is the image used by the validation Job to start a Pod that
	// requests one PPU and asserts it can see /dev/alixpu_ppu*.
	// +optional
	TestImage string `json:"testImage,omitempty"`
}

// CommonSpec is merged into every DaemonSet and Job the operator renders.
// It exists so that cluster-wide knobs (tolerations, image pull secrets,
// resources, labels) are written once instead of being duplicated on seven
// near-identical component structs. Per-component fields still win.
type CommonSpec struct {
	// NodeSelector is merged with each component's own selector. The component
	// selector wins on key collisions.
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// Tolerations replace the component defaults when non-empty.
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// Resources are applied to the agent container of every component.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// ImagePullSecrets are attached to every pod template.
	// +optional
	ImagePullSecrets []string `json:"imagePullSecrets,omitempty"`

	// PriorityClassName overrides the component default.
	// +optional
	PriorityClassName string `json:"priorityClassName,omitempty"`

	// HostNetwork runs the agent in the host network namespace. The reference
	// device plugin sets this; it is harmless for the agent and required by
	// some CNIs for kubelet socket access.
	// +optional
	HostNetwork bool `json:"hostNetwork,omitempty"`

	// Privileged grants the agent privileged access. Required on nodes whose
	// device cgroup denies /dev/alixpu-caps to unprivileged containers.
	// +optional
	Privileged bool `json:"privileged,omitempty"`

	// Labels are merged into every pod template.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`

	// Annotations are merged into every pod template.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// PPUClusterPolicySpec is the whole desired state of the PPU stack.
type PPUClusterPolicySpec struct {
	// Namespace is where the operator installs its components. Immutable in
	// practice: moving it is a reinstall, not a patch.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Common is merged into every component.
	// +optional
	Common CommonSpec `json:"common,omitempty"`

	NodeFeature  NodeFeatureSpec  `json:"nodeFeature,omitempty"`
	Driver       DriverSpec       `json:"driver,omitempty"`
	DevicePlugin DevicePluginSpec `json:"devicePlugin,omitempty"`
	Labeler      LabelerSpec      `json:"labeler,omitempty"`
	Topology     TopologySpec     `json:"topology,omitempty"`
	Metrics      MetricsSpec      `json:"metrics,omitempty"`
	Exporter     ExporterSpec     `json:"exporter,omitempty"`
	Validator    ValidatorSpec    `json:"validator,omitempty"`
}

// ComponentStatus is one component's observed state.
type ComponentStatus struct {
	Name    string `json:"name"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
	Version string `json:"version,omitempty"`

	// Ready and Desired are replica counts for DaemonSet-backed components and
	// success/failure counts for Job-backed ones. They exist so that operators
	// can see a partial rollout without running kubectl get ds.
	Ready   int32 `json:"ready,omitempty"`
	Desired int32 `json:"desired,omitempty"`

	UpdatedAt metav1.Time `json:"updatedAt,omitempty"`
}

// NodeSummary aggregates node facts so that a single kubectl get shows whether
// the cluster actually has usable cards.
type NodeSummary struct {
	Total     int32 `json:"total,omitempty"`
	Installed int32 `json:"installed,omitempty"`
	Ready     int32 `json:"ready,omitempty"`
	Devices   int32 `json:"devices,omitempty"`
}

// PPUClusterPolicyStatus is the observed state.
type PPUClusterPolicyStatus struct {
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Phase is one of Pending, NotReady, Ready, Error.
	Phase string `json:"phase,omitempty"`

	// Components is ordered by reconciliation order, so reading the list top
	// to bottom answers "which component broke first".
	Components []ComponentStatus `json:"components,omitempty"`

	Conditions []metav1.Condition `json:"conditions,omitempty"`

	Nodes NodeSummary `json:"nodes,omitempty"`

	LastReconcileTime metav1.Time `json:"lastReconcileTime,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,shortName=ppucp
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Nodes",type=integer,JSONPath=`.status.nodes.installed`
// +kubebuilder:printcolumn:name="Devices",type=integer,JSONPath=`.status.nodes.devices`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// PPUClusterPolicy is the Schema for the ppuclusterpolicies API. It is a
// cluster-scoped singleton named "cluster"; the controller refuses to
// reconcile a second object so that two policies cannot fight.
type PPUClusterPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PPUClusterPolicySpec   `json:"spec,omitempty"`
	Status PPUClusterPolicyStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PPUClusterPolicyList contains a list of PPUClusterPolicy.
type PPUClusterPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PPUClusterPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(&PPUClusterPolicy{}, &PPUClusterPolicyList{})
}
