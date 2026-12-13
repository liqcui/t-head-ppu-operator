package deviceplugin

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

func TestRenderGatesOnGPUReadyAndPrivileged(t *testing.T) {
	p := &v1alpha1.PPUClusterPolicy{Spec: v1alpha1.PPUClusterPolicySpec{
		DevicePlugin: v1alpha1.DevicePluginSpec{
			ResourceName: "alibabacloud.com/ppu",
			SDKPath:      "/opt/PPU_SDK",
			AllocateEnv:  []string{"PPU_VISIBLE_DEVICES={INDICES}"},
		},
	}}
	objs, err := New(nil, "thead-operator", "agent:v1").Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	ds := objs[0].(*appsv1.DaemonSet)
	if !ds.Spec.Template.Spec.HostNetwork {
		t.Error("device plugin must use host networking")
	}
	if ds.Spec.Template.Spec.DNSPolicy != "ClusterFirstWithHostNet" {
		t.Errorf("dnsPolicy = %q", ds.Spec.Template.Spec.DNSPolicy)
	}
	sc := ds.Spec.Template.Spec.Containers[0].SecurityContext
	if sc == nil || sc.Privileged == nil || !*sc.Privileged {
		t.Error("device plugin must be privileged for /dev/alixpu-caps")
	}
	term := ds.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0]
	if len(term.MatchExpressions) != 1 || term.MatchExpressions[0].Key != "ppu.alibabacloud.com/gpu.ready" {
		t.Errorf("node affinity = %+v", term)
	}
	args := strings.Join(ds.Spec.Template.Spec.Containers[0].Args, " ")
	for _, want := range []string{"--resource-name=alibabacloud.com/ppu", "--sdk-path=/opt/PPU_SDK", "--allocate-env=PPU_VISIBLE_DEVICES={INDICES}"} {
		if !strings.Contains(args, want) {
			t.Errorf("args missing %q: %s", want, args)
		}
	}
	var sdkMount, etcPPU bool
	for _, m := range ds.Spec.Template.Spec.Containers[0].VolumeMounts {
		if m.MountPath == "/opt/PPU_SDK" {
			sdkMount = true
		}
	}
	for _, v := range ds.Spec.Template.Spec.Volumes {
		if v.HostPath != nil && v.HostPath.Path == "/etc/ppu" {
			etcPPU = v.HostPath.Type != nil && *v.HostPath.Type == "DirectoryOrCreate"
		}
	}
	if !sdkMount {
		t.Error("SDK path is not mounted")
	}
	if !etcPPU {
		t.Error("/etc/ppu must be DirectoryOrCreate")
	}
}
