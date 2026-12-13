package driver

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

func TestRenderUsesRealNodeAffinityAndSDK(t *testing.T) {
	p := &v1alpha1.PPUClusterPolicy{Spec: v1alpha1.PPUClusterPolicySpec{
		Driver:       v1alpha1.DriverSpec{MinVersion: "2.3.1"},
		DevicePlugin: v1alpha1.DevicePluginSpec{SDKPath: "/opt/PPU_SDK"},
		Common:       v1alpha1.CommonSpec{HostNetwork: true},
	}}
	objs, err := New(nil, "thead-operator", "agent:v1").Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	ds := objs[0].(*appsv1.DaemonSet)
	if ds.Name != "ppu-driver-check" {
		t.Errorf("name = %q", ds.Name)
	}
	if !ds.Spec.Template.Spec.HostNetwork {
		t.Error("common.hostNetwork was not merged")
	}
	terms := ds.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	var keys []string
	for _, term := range terms {
		for _, e := range term.MatchExpressions {
			keys = append(keys, e.Key)
		}
	}
	joined := strings.Join(keys, ",")
	for _, want := range []string{"ppu.alibabacloud.com/device", "thead.com/ppu.present", "feature.node.kubernetes.io/pci-0302_1ded.present"} {
		if !strings.Contains(joined, want) {
			t.Errorf("node affinity missing %q: %v", want, keys)
		}
	}
	var foundEtcPPU bool
	for _, hp := range ds.Spec.Template.Spec.Volumes {
		if hp.HostPath != nil && hp.HostPath.Path == "/etc/ppu" {
			foundEtcPPU = hp.HostPath.Type != nil && *hp.HostPath.Type == "DirectoryOrCreate"
		}
	}
	if !foundEtcPPU {
		t.Error("/etc/ppu must be DirectoryOrCreate so nodes without facts still schedule")
	}
	var args string
	for _, c := range ds.Spec.Template.Spec.Containers {
		args = strings.Join(c.Args, " ")
	}
	if !strings.Contains(args, "--sdk-path=/opt/PPU_SDK") {
		t.Errorf("args = %q", args)
	}
	if !strings.Contains(args, "--min-driver-version=2.3.1") {
		t.Errorf("args = %q", args)
	}
}

func TestManagedModeRendersInstaller(t *testing.T) {
	for _, mode := range []string{"auto", "managed"} {
		p := &v1alpha1.PPUClusterPolicy{Spec: v1alpha1.PPUClusterPolicySpec{
			Driver: v1alpha1.DriverSpec{Mode: mode, ManagedImage: "installer:v1"},
		}}
		objs, err := New(nil, "thead-operator", "agent:v1").Render(context.Background(), p)
		if err != nil {
			t.Fatalf("mode=%s: %v", mode, err)
		}
		if len(objs) != 2 {
			t.Fatalf("mode=%s objs=%d, want installer+watchdog", mode, len(objs))
		}
		inst := objs[0].(*appsv1.DaemonSet)
		if inst.Name != "ppu-driver-installer" {
			t.Errorf("mode=%s installer name = %q", mode, inst.Name)
		}
		c := inst.Spec.Template.Spec.Containers[0]
		if c.Image != "installer:v1" {
			t.Errorf("mode=%s image = %q", mode, c.Image)
		}
		if len(c.Command) != 2 || c.Command[0] != "/bin/sh" || len(c.Args) != 1 {
			t.Errorf("mode=%s command/args = %v %v", mode, c.Command, c.Args)
		}
		sc := c.SecurityContext
		if sc == nil || sc.Privileged == nil || !*sc.Privileged {
			t.Errorf("mode=%s installer must be privileged", mode)
		}
		if sc.ReadOnlyRootFilesystem == nil || *sc.ReadOnlyRootFilesystem {
			t.Errorf("mode=%s installer needs a writable root", mode)
		}
		var libModules bool
		for _, v := range inst.Spec.Template.Spec.Volumes {
			if v.HostPath != nil && v.HostPath.Path == "/lib/modules" {
				libModules = true
			}
		}
		if !libModules {
			t.Errorf("mode=%s installer must mount /lib/modules", mode)
		}
	}
}

func TestHostModeHasNoInstaller(t *testing.T) {
	for _, mode := range []string{"", "host"} {
		p := &v1alpha1.PPUClusterPolicy{Spec: v1alpha1.PPUClusterPolicySpec{
			Driver: v1alpha1.DriverSpec{Mode: mode},
		}}
		objs, err := New(nil, "thead-operator", "agent:v1").Render(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		if len(objs) != 1 {
			t.Fatalf("mode=%q objs=%d, want watchdog only", mode, len(objs))
		}
	}
}
