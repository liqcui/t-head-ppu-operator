// Package deviceplugin implements the kubelet device plugin gRPC surface for
// T-Head PPU cards.
//
// The contract with kubelet is narrow on purpose: advertise a list of device
// IDs, and on Allocate return the /dev paths to bind into the container. There
// is no runtime hook, no CDI and no driver library to mount — the application
// image carries the SAIL SDK itself. That is why this file is ~200 lines and
// not ~2000.
package deviceplugin

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"k8s.io/klog/v2"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

// Server hosts exactly one (resource, socket) pair. kubelet keys plugins by
// resource name, so a second resource would need a second Server and socket.
type Server struct {
	pluginapi.UnimplementedDevicePluginServer

	resourceName string
	devRoot      string
	allocateEnv  []string

	socketPath string
	grpcServer *grpc.Server

	mu       sync.RWMutex
	devices  map[string]ppu.Device
	order    []string
	updateCh chan struct{}

	stopOnce sync.Once
	stopped  chan struct{}

	// statFunc is indirected so tests can validate Allocate without real
	// character devices. Production uses os.Stat.
	statFunc func(string) (os.FileInfo, error)
}

// NewServer builds a device plugin server. allocateEnv entries use {INDICES}
// and {UUIDS} placeholders, expanded at Allocate time.
func NewServer(resourceName, devRoot string, allocateEnv []string) *Server {
	return &Server{
		resourceName: resourceName,
		devRoot:      devRoot,
		allocateEnv:  allocateEnv,
		devices:      map[string]ppu.Device{},
		updateCh:     make(chan struct{}, 1),
		stopped:      make(chan struct{}),
		statFunc:     os.Stat,
	}
}

// Start creates the unix socket and serves gRPC on it.
func (s *Server) Start(socketPath string) error {
	// A stale socket from a previous crash makes Listen fail with EADDRINUSE.
	// Removing it is safe: kubelet re-registers from scratch anyway.
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale socket %s: %w", socketPath, err)
	}

	lis, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listen %s: %w", socketPath, err)
	}

	s.socketPath = socketPath
	s.grpcServer = grpc.NewServer()
	pluginapi.RegisterDevicePluginServer(s.grpcServer, s)

	go func() {
		if err := s.grpcServer.Serve(lis); err != nil && err != grpc.ErrServerStopped {
			klog.Errorf("device plugin gRPC serve stopped: %v", err)
		}
	}()

	klog.Infof("device plugin %s listening on %s", s.resourceName, socketPath)
	return nil
}

// Stop shuts the gRPC server down and removes the socket.
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		if s.grpcServer != nil {
			s.grpcServer.Stop()
		}
		close(s.stopped)
		if s.socketPath != "" {
			_ = os.Remove(s.socketPath)
		}
	})
}

// SocketPath returns the path the server listens on.
func (s *Server) SocketPath() string { return s.socketPath }

// Update replaces the advertised device set.
//
// Only allocatable devices are advertised. Unhealthy/Unknown cards disappear
// from kubelet's view without a restart, which is the mechanism that takes a
// broken card out of the schedulable pool.
func (s *Server) Update(devices []ppu.Device) {
	next := make(map[string]ppu.Device, len(devices))
	order := make([]string, 0, len(devices))
	for _, d := range devices {
		if !d.Health.Allocatable() {
			continue
		}
		id := d.ID()
		next[id] = d
		order = append(order, id)
	}

	s.mu.Lock()
	changed := len(order) != len(s.order)
	if !changed {
		for i, id := range order {
			if s.order[i] != id {
				changed = true
				break
			}
		}
	}
	s.devices = next
	s.order = order
	s.mu.Unlock()

	if !changed {
		return
	}
	klog.Infof("advertising %d device(s) for %s: %v", len(order), s.resourceName, order)
	select {
	case s.updateCh <- struct{}{}:
	default:
		// A pending notification already covers this change.
	}
}

func (s *Server) snapshot() []*pluginapi.Device {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*pluginapi.Device, 0, len(s.order))
	for _, id := range s.order {
		d := s.devices[id]
		out = append(out, &pluginapi.Device{
			ID:     id,
			Health: pluginapi.Healthy, // unhealthy cards are never advertised
			Topology: &pluginapi.TopologyInfo{Nodes: []*pluginapi.NUMANode{
				{ID: numaID(d.NUMA)},
			}},
		})
	}
	return out
}

// ListAndWatch is the only mandatory streaming RPC: kubelet expects an initial
// list and then every change, forever.
func (s *Server) ListAndWatch(_ *pluginapi.Empty, stream pluginapi.DevicePlugin_ListAndWatchServer) error {
	if err := stream.Send(&pluginapi.ListAndWatchResponse{Devices: s.snapshot()}); err != nil {
		return err
	}
	for {
		select {
		case <-s.stopped:
			return nil
		case <-s.updateCh:
			if err := stream.Send(&pluginapi.ListAndWatchResponse{Devices: s.snapshot()}); err != nil {
				return err
			}
		case <-stream.Context().Done():
			return nil
		}
	}
}

// Allocate binds the requested cards into the container.
//
// The response intentionally contains no Mounts: the host provides only device
// nodes, the user-space runtime lives inside the workload image.
func (s *Server) Allocate(ctx context.Context, req *pluginapi.AllocateRequest) (*pluginapi.AllocateResponse, error) {
	resp := &pluginapi.AllocateResponse{}

	for _, creq := range req.ContainerRequests {
		cresp := &pluginapi.ContainerAllocateResponse{}

		indices := make([]string, 0, len(creq.DevicesIDs))
		uuids := make([]string, 0, len(creq.DevicesIDs))

		for _, id := range creq.DevicesIDs {
			s.mu.RLock()
			d, ok := s.devices[id]
			s.mu.RUnlock()
			if !ok {
				return nil, fmt.Errorf("requested device %q is not advertised", id)
			}
			// Re-check at Allocate time: a card can become unhealthy between
			// the last ListAndWatch and container creation.
			if !d.Health.Allocatable() {
				return nil, fmt.Errorf("requested device %q is not healthy (%s)", id, d.Health)
			}
			if len(d.DevNodes) == 0 {
				return nil, fmt.Errorf("requested device %q has no verified /dev node", id)
			}
			paths := ppu.ResolveCardNode(s.devRoot, d)
			stat := s.statFunc
			if stat == nil {
				stat = os.Stat
			}
			for _, p := range paths {
				if _, err := stat(p); err != nil {
					return nil, fmt.Errorf("device node %s unavailable: %w", p, err)
				}
				cresp.Devices = append(cresp.Devices, &pluginapi.DeviceSpec{
					ContainerPath: p,
					HostPath:      p,
					Permissions:   "rw",
				})
			}
			indices = append(indices, fmt.Sprintf("%d", d.Index))
			uuids = append(uuids, d.UUID)
		}

		if len(s.allocateEnv) > 0 {
			cresp.Envs = map[string]string{}
			for _, tmpl := range s.allocateEnv {
				kv := strings.SplitN(tmpl, "=", 2)
				if len(kv) != 2 {
					klog.Warningf("ignoring malformed --allocate-env %q", tmpl)
					continue
				}
				val := strings.ReplaceAll(kv[1], "{INDICES}", strings.Join(indices, ","))
				val = strings.ReplaceAll(val, "{UUIDS}", strings.Join(uuids, ","))
				cresp.Envs[kv[0]] = val
			}
		}

		resp.ContainerResponses = append(resp.ContainerResponses, cresp)
	}

	return resp, nil
}

// GetDevicePluginOptions declares what we support. PreStartContainer stays off
// because there is no per-container reset step for PPU; GetPreferredAllocation
// is implemented below, so advertise it.
func (s *Server) GetDevicePluginOptions(context.Context, *pluginapi.Empty) (*pluginapi.DevicePluginOptions, error) {
	return &pluginapi.DevicePluginOptions{
		PreStartRequired:                false,
		GetPreferredAllocationAvailable: true,
	}, nil
}

// GetPreferredAllocation lets kubelet delegate card picking. We prefer the
// first N healthy cards in NUMA-contiguous order, which keeps a multi-card pod
// on one socket when possible.
func (s *Server) GetPreferredAllocation(_ context.Context, req *pluginapi.PreferredAllocationRequest) (*pluginapi.PreferredAllocationResponse, error) {
	resp := &pluginapi.PreferredAllocationResponse{}

	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, creq := range req.ContainerRequests {
		available := make(map[string]ppu.Device, len(creq.AvailableDeviceIDs))
		for _, id := range creq.AvailableDeviceIDs {
			if d, ok := s.devices[id]; ok {
				available[id] = d
			}
		}

		picked := []string{}
		seenNUMA := map[int]bool{}
		// Pass 1: keep the allocation on one NUMA node.
		for _, id := range creq.AvailableDeviceIDs {
			if len(picked) == int(creq.AllocationSize) {
				break
			}
			d, ok := available[id]
			if !ok {
				continue
			}
			if len(seenNUMA) == 0 || seenNUMA[d.NUMA] {
				picked = append(picked, id)
				seenNUMA[d.NUMA] = true
			}
		}
		// Pass 2: fill the remainder regardless of NUMA.
		for _, id := range creq.AvailableDeviceIDs {
			if len(picked) == int(creq.AllocationSize) {
				break
			}
			if _, ok := available[id]; !ok {
				continue
			}
			dup := false
			for _, p := range picked {
				if p == id {
					dup = true
					break
				}
			}
			if !dup {
				picked = append(picked, id)
			}
		}

		resp.ContainerResponses = append(resp.ContainerResponses, &pluginapi.ContainerPreferredAllocationResponse{
			DeviceIDs: picked,
		})
	}

	return resp, nil
}

func numaID(n int) int64 {
	if n < 0 {
		return 0
	}
	return int64(n)
}

// dialUnix opens a gRPC client to a unix socket with a bounded timeout.
func dialUnix(ctx context.Context, socket string) (*grpc.ClientConn, error) {
	return grpc.DialContext(ctx, "unix:"+socket,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithBlock(),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", strings.TrimPrefix(addr, "unix:"))
		}),
	)
}

// socketFile is a small helper used by tests and the manager.
func socketFile(dir, resourceName string) string {
	safe := strings.NewReplacer("/", "-", ".", "-").Replace(resourceName)
	return filepath.Join(dir, safe+"-device-plugin.sock")
}
