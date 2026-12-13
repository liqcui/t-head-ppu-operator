package deviceplugin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"k8s.io/klog/v2"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

// Manager owns the lifecycle that a device plugin always needs but that naive
// implementations forget:
//
//   - create the socket under kubelet's device-plugin directory;
//   - register with kubelet, and re-register whenever kubelet restarts
//     (kubelet drops its plugin registry but our process keeps running, so the
//     node silently loses all PPU capacity);
//   - keep the advertised set in sync with the discovered set.
//
// The kubelet restart problem is the single most common field failure for
// hand-written plugins described in the upstream project's documentation.
type Manager struct {
	// ResourceName is the extended resource, e.g. alibabacloud.com/ppu.
	ResourceName string
	// DevicePluginDir is kubelet's --device-plugin-dir, normally
	// /var/lib/kubelet/device-plugins.
	DevicePluginDir string
	// DevRoot is the host /dev as seen inside the agent container.
	DevRoot string
	// AllocateEnv holds "--allocate-env" templates.
	AllocateEnv []string

	server     *Server
	socketPath string

	registered     bool
	lastKubeletSig string
}

// Run blocks until ctx is cancelled, reconciling every interval.
func (m *Manager) Run(ctx context.Context, source func(context.Context) ([]ppu.Device, error), interval time.Duration) error {
	if m.ResourceName == "" {
		return fmt.Errorf("deviceplugin: ResourceName is required")
	}
	if interval <= 0 {
		interval = 5 * time.Second
	}
	if m.DevicePluginDir == "" {
		m.DevicePluginDir = "/var/lib/kubelet/device-plugins"
	}
	m.socketPath = socketFile(m.DevicePluginDir, m.ResourceName)
	m.server = NewServer(m.ResourceName, m.DevRoot, m.AllocateEnv)

	// One immediate pass so the socket exists before kubelet's next scan.
	if err := m.reconcile(ctx, source); err != nil {
		klog.Errorf("initial reconcile: %v", err)
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			m.server.Stop()
			return nil
		case <-ticker.C:
			if err := m.reconcile(ctx, source); err != nil {
				// A discovery failure must not take the plugin down: keeping
				// the previous list is better than advertising zero cards.
				klog.Errorf("reconcile: %v", err)
			}
		}
	}
}

func (m *Manager) reconcile(ctx context.Context, source func(context.Context) ([]ppu.Device, error)) error {
	devices, err := source(ctx)
	if err != nil {
		return fmt.Errorf("discover: %w", err)
	}
	m.server.Update(devices)

	if err := m.ensureServer(ctx); err != nil {
		return err
	}
	return m.ensureRegistered(ctx)
}

// ensureServer makes sure our gRPC endpoint is alive.
//
// kubelet deletes unknown sockets in its device-plugin directory on startup,
// so "socket file missing" is the reliable signal that we must listen again.
func (m *Manager) ensureServer(ctx context.Context) error {
	if _, err := os.Stat(m.socketPath); err == nil {
		// A socket file can outlive a crashed process. Probe it; a stale
		// socket must be replaced or kubelet will keep dialing a dead inode.
		if err := m.waitForServer(ctx); err == nil {
			return nil
		}
		klog.Warningf("device plugin socket %s exists but is not serving; replacing it", m.socketPath)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat socket: %w", err)
	}

	if m.server.SocketPath() != "" {
		// The old listener is still bound to an unlinked inode; stop it before
		// rebinding, otherwise the new gRPC server would be unreachable.
		m.server.Stop()
		m.server = NewServer(m.ResourceName, m.DevRoot, m.AllocateEnv)
		m.registered = false
		klog.Warningf("device plugin socket %s disappeared (kubelet restart?); restarting endpoint", m.socketPath)
	}

	if err := m.server.Start(m.socketPath); err != nil {
		return fmt.Errorf("start server: %w", err)
	}
	m.registered = false
	return nil
}

// ensureRegistered registers with kubelet when needed.
//
// The kubelet socket signature (mtime+size) is checked every pass. kubelet
// recreates its socket on restart; that is the only observable signal
// available to a plugin, and missing it means the node silently has 0 cards.
func (m *Manager) ensureRegistered(ctx context.Context) error {
	sig := kubeletSignature(m.DevicePluginDir)
	if sig != m.lastKubeletSig {
		if m.lastKubeletSig != "" {
			klog.Infof("kubelet socket changed (%s -> %s), re-registering", m.lastKubeletSig, sig)
			m.registered = false
		}
		m.lastKubeletSig = sig
	}

	if m.registered {
		return nil
	}

	if err := m.waitForServer(ctx); err != nil {
		return err
	}

	kubeletSock := filepath.Join(m.DevicePluginDir, "kubelet.sock")
	conn, err := dialUnix(ctx, kubeletSock)
	if err != nil {
		return fmt.Errorf("dial kubelet %s: %w", kubeletSock, err)
	}
	defer func() { _ = conn.Close() }()

	req := &pluginapi.RegisterRequest{
		Version:      pluginapi.Version,
		Endpoint:     filepath.Base(m.socketPath),
		ResourceName: m.ResourceName,
	}
	if _, err := pluginapi.NewRegistrationClient(conn).Register(ctx, req); err != nil {
		return fmt.Errorf("register %s: %w", m.ResourceName, err)
	}

	m.registered = true
	klog.Infof("registered %s with kubelet (endpoint %s)", m.ResourceName, req.Endpoint)
	return nil
}

// waitForServer blocks until our own gRPC endpoint answers, so that we never
// register a socket kubelet cannot connect to (which yields a broken plugin
// that only shows up as "no allocatable resource" later).
func (m *Manager) waitForServer(ctx context.Context) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := dialUnix(ctx, m.socketPath)
		if err == nil {
			_, err = pluginapi.NewDevicePluginClient(conn).GetDevicePluginOptions(ctx, &pluginapi.Empty{})
			_ = conn.Close()
			if err == nil {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("device plugin endpoint %s never became ready: %v", m.socketPath, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// kubeletSignature fingerprints kubelet.sock. inode is not exposed portably, so
// mtime+size is used; kubelet's socket size changes between restarts in
// practice, and the fallback (mtime) alone is enough on Linux.
func kubeletSignature(dir string) string {
	fi, err := os.Stat(filepath.Join(dir, "kubelet.sock"))
	if err != nil {
		return "absent"
	}
	return fmt.Sprintf("%d-%d", fi.ModTime().UnixNano(), fi.Size())
}

// SocketPath exposes the endpoint for logging.
func (m *Manager) SocketPath() string { return m.socketPath }
