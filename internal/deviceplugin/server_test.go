package deviceplugin

import (
	"context"
	"os"
	"testing"

	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

func TestAllocateAndPreferredAllocation(t *testing.T) {
	s := NewServer("alibabacloud.com/ppu", "/dev", []string{
		"PPU_VISIBLE_DEVICES={INDICES}",
		"PPU_DEVICE_UUIDS={UUIDS}",
	})
	s.statFunc = func(string) (os.FileInfo, error) { return nil, nil }
	s.Update([]ppu.Device{
		{Index: 0, UUID: "GPU-0", NUMA: 0, Health: ppu.HealthHealthy, DevNodes: []string{"/dev/alixpu_ppu0"}},
		{Index: 1, UUID: "GPU-1", NUMA: 0, Health: ppu.HealthHealthy, DevNodes: []string{"/dev/alixpu_ppu1"}},
	})

	resp, err := s.Allocate(context.Background(), &pluginapi.AllocateRequest{
		ContainerRequests: []*pluginapi.ContainerAllocateRequest{{DevicesIDs: []string{"GPU-0"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cr := resp.ContainerResponses[0]
	var paths []string
	for _, d := range cr.Devices {
		paths = append(paths, d.ContainerPath)
	}
	want := map[string]bool{"/dev/alixpu_ppu0": false, "/dev/alixpu": false, "/dev/alixpu_ctl": false}
	for _, p := range paths {
		if _, ok := want[p]; ok {
			want[p] = true
		}
	}
	for p, found := range want {
		if !found {
			t.Errorf("missing %s in %v", p, paths)
		}
	}
	if cr.Envs["PPU_VISIBLE_DEVICES"] != "0" {
		t.Errorf("env = %v", cr.Envs)
	}
	if cr.Envs["PPU_DEVICE_UUIDS"] != "GPU-0" {
		t.Errorf("env = %v", cr.Envs)
	}

	pref, err := s.GetPreferredAllocation(context.Background(), &pluginapi.PreferredAllocationRequest{
		ContainerRequests: []*pluginapi.ContainerPreferredAllocationRequest{{
			AvailableDeviceIDs: []string{"GPU-0", "GPU-1"},
			AllocationSize:     2,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := pref.ContainerResponses[0].DeviceIDs; len(got) != 2 {
		t.Errorf("preferred = %v", got)
	}
}

func TestSocketFileName(t *testing.T) {
	if got := socketFile("/var/lib/kubelet/device-plugins", "alibabacloud.com/ppu"); got != "/var/lib/kubelet/device-plugins/alibabacloud-com-ppu-device-plugin.sock" {
		t.Errorf("socketFile = %q", got)
	}
}
