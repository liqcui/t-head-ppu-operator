package component

import (
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

// ResolveImage applies spec.Image / spec.Version over the operator default.
//
// Keeping version separate from image means a version bump does not force every
// cluster to repeat the registry path, which is where typos happen.
func ResolveImage(defaultImage string, spec v1alpha1.ComponentSpec) string {
	if spec.Image != "" {
		if spec.Version != "" {
			return stripTag(spec.Image) + ":" + spec.Version
		}
		return spec.Image
	}
	if spec.Version != "" {
		return stripTag(defaultImage) + ":" + spec.Version
	}
	return defaultImage
}

// stripTag removes a trailing :tag but leaves a registry port intact
// ("registry:5000/img:tag" -> "registry:5000/img").
func stripTag(image string) string {
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		return image[:i]
	}
	return image
}

// LabelPrefix returns the label prefix in force for this policy.
func LabelPrefix(p *v1alpha1.PPUClusterPolicy) string {
	if p == nil || p.Spec.Labeler.LabelPrefix == "" {
		return "ppu.alibabacloud.com/"
	}
	prefix := p.Spec.Labeler.LabelPrefix
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return prefix
}

// TargetNamespace resolves where components live.
func TargetNamespace(p *v1alpha1.PPUClusterPolicy, fallback string) string {
	if p != nil && p.Spec.Namespace != "" {
		return p.Spec.Namespace
	}
	return fallback
}

// AllTolerations tolerates every taint. Used by components that must reach
// nodes the operator does not control: the labeler (PPU nodes may be tainted),
// the driver installer (a cordoned or dedicated node still needs its KMD) and
// the exporter (it must report on unhealthy nodes too).
func AllTolerations() []corev1.Toleration {
	return []corev1.Toleration{{
		Operator: corev1.TolerationOpExists,
	}}
}

// AgentServiceAccount is the identity shared by every agent DaemonSet. One
// account, one ClusterRole (nodes patch + get), no secrets.
const AgentServiceAccount = "ppu-agent"

// DefaultResourceName mirrors the ACK plugin so existing manifests keep working.
const DefaultResourceName = "alibabacloud.com/ppu"

// DefaultMetricsPort is the exporter port used by Service and DaemonSet alike.
const DefaultMetricsPort int32 = 9402
