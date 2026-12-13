// Package v1alpha1 contains the API schema for the T-Head PPU operator.
//
// The group is ppu.alibabacloud.com. It is deliberately the same prefix used for the
// node labels written by the operator, so that a single grep over a cluster
// finds both the API objects and the node facts.
//
// +groupName=ppu.alibabacloud.com
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

// GroupName is the API group of every object this operator owns.
const GroupName = "ppu.alibabacloud.com"

// Version is the only served version. v1alpha1 because the spec is still
// expected to grow fields (MIG, slicing) without conversion guarantees.
const Version = "v1alpha1"

var (
	// GroupVersion is group version used to register these objects.
	GroupVersion = schema.GroupVersion{Group: GroupName, Version: Version}

	// SchemeBuilder is used to add go types to the GroupVersionKind scheme.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the types in this group-version to the given scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

// Resource takes an unqualified resource name and returns a Group qualified
// GroupResource. Useful for RBAC and for building dynamic clients.
func Resource(resource string) schema.GroupResource {
	return GroupVersion.WithResource(resource).GroupResource()
}
