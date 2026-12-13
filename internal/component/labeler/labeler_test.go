package labeler

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

func TestRenderOnlyOnPPUNodes(t *testing.T) {
	p := &v1alpha1.PPUClusterPolicy{Spec: v1alpha1.PPUClusterPolicySpec{
		Common:       v1alpha1.CommonSpec{NodeSelector: map[string]string{"ppu.alibabacloud.com/device": "true"}},
		DevicePlugin: v1alpha1.DevicePluginSpec{SDKPath: "/opt/PPU_SDK"},
	}}
	objs, err := New(nil, "thead-operator", "agent:v1").Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	ds := objs[0].(*appsv1.DaemonSet)
	if ds.Spec.Template.Spec.Affinity == nil || ds.Spec.Template.Spec.Affinity.NodeAffinity == nil {
		t.Fatal("labeler must carry a PPU node affinity")
	}
	terms := ds.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	var keys []string
	for _, term := range terms {
		for _, e := range term.MatchExpressions {
			keys = append(keys, e.Key)
		}
	}
	found := false
	for _, k := range keys {
		if k == "ppu.alibabacloud.com/device" || k == "thead.com/ppu.present" {
			found = true
		}
	}
	if !found {
		t.Errorf("labeler must select PPU nodes, got %v", keys)
	}
	if len(ds.Spec.Template.Spec.Tolerations) == 0 {
		t.Error("labeler must tolerate every taint")
	}
	var etcPPU, sdk bool
	for _, v := range ds.Spec.Template.Spec.Volumes {
		if v.HostPath != nil && v.HostPath.Path == "/etc/ppu" {
			etcPPU = v.HostPath.Type != nil && *v.HostPath.Type == "DirectoryOrCreate"
		}
		if v.HostPath != nil && v.HostPath.Path == "/opt/PPU_SDK" {
			sdk = true
		}
	}
	if !etcPPU {
		t.Error("/etc/ppu must be DirectoryOrCreate")
	}
	if !sdk {
		t.Error("labeler must mount the SDK when sdkPath is set")
	}
}
