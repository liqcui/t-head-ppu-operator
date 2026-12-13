package exporter

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

func TestRenderOfficialExporter(t *testing.T) {
	p := &v1alpha1.PPUClusterPolicy{Spec: v1alpha1.PPUClusterPolicySpec{
		Exporter: v1alpha1.ExporterSpec{
			ComponentSpec: v1alpha1.ComponentSpec{Image: "official/exporter:v1"},
			Port:          9410,
			PodResources:  true,
		},
	}}
	objs, err := New(nil, "thead-operator").Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2 {
		t.Fatalf("objs = %d, want DaemonSet+Service", len(objs))
	}
	ds := objs[0].(*appsv1.DaemonSet)
	if ds.Name != "ppu-exporter" {
		t.Errorf("name = %q", ds.Name)
	}
	c := ds.Spec.Template.Spec.Containers[0]
	if c.Image != "official/exporter:v1" {
		t.Errorf("image = %q", c.Image)
	}
	if len(c.Command) != 2 || c.Command[0] != "/bin/sh" || len(c.Args) != 1 {
		t.Errorf("command/args = %v %v", c.Command, c.Args)
	}
	if !strings.Contains(c.Args[0], "ppu-amperf-exporter-entrypoint.sh") {
		t.Errorf("args = %q", c.Args[0])
	}
	if sc := c.SecurityContext; sc == nil || sc.Privileged == nil || !*sc.Privileged {
		t.Error("exporter must be privileged")
	}
	if sc := c.SecurityContext; sc == nil || sc.ReadOnlyRootFilesystem == nil || *sc.ReadOnlyRootFilesystem {
		t.Error("exporter needs a writable root for the libdcgm symlink")
	}
	if len(c.Ports) != 1 || c.Ports[0].ContainerPort != 9410 {
		t.Errorf("ports = %v", c.Ports)
	}
	var sdk, podResources, runtimeSocket bool
	for _, v := range ds.Spec.Template.Spec.Volumes {
		if v.HostPath == nil {
			continue
		}
		switch v.HostPath.Path {
		case "/opt/PPU_SDK":
			sdk = true
		case "/var/lib/kubelet/pod-resources":
			podResources = true
		case DefaultRuntimeSocket:
			runtimeSocket = true
		}
	}
	if !sdk || !podResources || !runtimeSocket {
		t.Errorf("volumes sdk=%v podResources=%v runtimeSocket=%v", sdk, podResources, runtimeSocket)
	}

	svc := objs[1].(*corev1.Service)
	if svc.Name != "ppu-exporter" || svc.Spec.Ports[0].Port != 9410 {
		t.Errorf("service = %+v", svc)
	}
	if svc.Spec.Selector["app"] != "ppu-exporter" {
		t.Errorf("selector = %v", svc.Spec.Selector)
	}
}

func TestRenderDefaults(t *testing.T) {
	p := &v1alpha1.PPUClusterPolicy{}
	objs, err := New(nil, "thead-operator").Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	ds := objs[0].(*appsv1.DaemonSet)
	if ds.Spec.Template.Spec.Containers[0].Image != DefaultImage {
		t.Errorf("image = %q, want default", ds.Spec.Template.Spec.Containers[0].Image)
	}
	if ds.Spec.Template.Spec.Containers[0].Ports[0].ContainerPort != DefaultPort {
		t.Errorf("port = %d", ds.Spec.Template.Spec.Containers[0].Ports[0].ContainerPort)
	}
}
