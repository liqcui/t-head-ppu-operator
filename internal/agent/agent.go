// Package agent is the node-side supervisor.
//
// It owns one thing: a single discovery loop whose snapshot is shared by every
// subsystem (device plugin, labeler, exporter, topology, driver watchdog).
// Subsystems run in their own goroutines with panic isolation, so a broken
// exporter cannot stop allocations.
package agent

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/liqcui/t-head-gpu-operator/internal/deviceplugin"
	"github.com/liqcui/t-head-gpu-operator/internal/exporter"
	"github.com/liqcui/t-head-gpu-operator/internal/labeler"
	"github.com/liqcui/t-head-gpu-operator/internal/nodealloc"
	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
	"github.com/liqcui/t-head-gpu-operator/internal/topology"
	"github.com/liqcui/t-head-gpu-operator/internal/validator"
)

// Mode selects the subsystem set.
type Mode string

const (
	ModeAll          Mode = "all"
	ModeDevicePlugin Mode = "device-plugin"
	ModeLabeler      Mode = "labeler"
	ModeDriver       Mode = "driver"
	ModeExporter     Mode = "exporter"
	ModeTopology     Mode = "topology"
	ModeValidator    Mode = "validator"
)

// snapshotTTL deduplicates discovery across subsystems. Every subsystem runs on
// its own ticker; without this an all-in-one agent would scan sysfs/procfs
// three times per period and could report three slightly different inventories
// during a hot-plug. Two seconds is short enough that a card appearing or
// disappearing is still visible by the next 5s loop.
const snapshotTTL = 2 * time.Second

// conditionInterval throttles node condition patches. A condition is a
// heartbeat, but 5s writes per node are pure API churn.
const conditionInterval = 30 * time.Second

// Config is the fully resolved runtime configuration. Every field has a
// command-line flag; the DaemonSet renders those flags from PPUClusterPolicy.
type Config struct {
	Mode         Mode
	NodeName     string
	LabelPrefix  string
	ResourceName string

	DevicePluginDir string
	DevRoot         string
	SysRoot         string
	ProcRoot        string

	SMIPath          string
	SDKLibPath       string
	FactsPath        string
	MinDriverVersion string
	AllocateEnv      []string

	MetricsAddr   string
	MetricsConfig string
	ScanPeriod    time.Duration
}

// DefaultConfig returns production defaults matching the upstream plugin.
func DefaultConfig() Config {
	return Config{
		Mode:            ModeAll,
		LabelPrefix:     ppu.DefaultLabelPrefix,
		ResourceName:    ppu.DefaultResourceName,
		DevicePluginDir: "/var/lib/kubelet/device-plugins",
		DevRoot:         "/dev",
		SysRoot:         "/sys",
		ProcRoot:        "/proc",
		FactsPath:       ppu.DefaultFactsPath,
		MetricsAddr:     ":9402",
		ScanPeriod:      5 * time.Second,
	}
}

// Agent supervises the subsystems.
type Agent struct {
	cfg Config

	mu              sync.Mutex
	subsystemErrors map[string]string

	exp *exporter.Exporter

	// kube is created lazily so that device-plugin-only mode can run without
	// a service account. It is safe to share a clientset across goroutines.
	kubeOnce sync.Once
	kube     kubernetes.Interface
	kubeErr  error

	// snapshot holds the most recent discovery result. All subsystems read
	// through snapshot() so they see the same inventory.
	snapMu  sync.Mutex
	snap    *ppu.Inventory
	snapErr error
	snapAt  time.Time

	// condition state deduplicates node condition patches.
	condMu     sync.Mutex
	condReady  bool
	condReason string
	condAt     time.Time
}

// New builds an agent. It does not touch the cluster until Run.
func New(cfg Config) *Agent {
	if cfg.ScanPeriod <= 0 {
		cfg.ScanPeriod = 5 * time.Second
	}
	return &Agent{
		cfg:             cfg,
		subsystemErrors: map[string]string{},
		exp:             exporter.New(),
	}
}

// Run blocks until ctx is cancelled or a fatal error occurs.
func (a *Agent) Run(ctx context.Context) error {
	node := a.cfg.NodeName
	if node == "" {
		node, _ = os.Hostname()
	}
	a.cfg.NodeName = node
	a.cfg.SMIPath = resolveSMIPath(a.cfg.SMIPath)
	a.exp.SetNodeName(node)
	if err := a.exp.SetWhitelist(a.cfg.MetricsConfig); err != nil {
		klog.Warningf("metrics whitelist %q: %v", a.cfg.MetricsConfig, err)
	}

	kube, err := a.kubeClient()
	if err != nil {
		// The device plugin and exporter alone do not need a client. Only the
		// labeler, driver watchdog, condition writer and topology need it.
		if a.modeNeedsKube() {
			return fmt.Errorf("agent: %w", err)
		}
		klog.Warningf("running without a Kubernetes client: %v", err)
	}

	klog.Infof("agent starting: mode=%s node=%s resource=%s labelPrefix=%s",
		a.cfg.Mode, node, a.cfg.ResourceName, a.cfg.LabelPrefix)

	switch a.cfg.Mode {
	case ModeValidator:
		return a.runValidator(ctx)
	case ModeDevicePlugin:
		return a.runDevicePlugin(ctx)
	case ModeLabeler:
		return a.runLabeler(ctx, kube)
	case ModeDriver:
		return a.runDriver(ctx, kube)
	case ModeExporter:
		return a.runExporterOnly(ctx)
	case ModeTopology:
		return a.runTopology(ctx, kube)
	case ModeAll:
		return a.runAll(ctx, kube)
	default:
		return fmt.Errorf("agent: unknown mode %q", a.cfg.Mode)
	}
}

func (a *Agent) modeNeedsKube() bool {
	switch a.cfg.Mode {
	case ModeDevicePlugin, ModeExporter, ModeValidator:
		return false
	}
	return true
}

// kubeClient creates the shared clientset once. Previously every condition
// patch built a fresh clientset, which churned connections and allocated a new
// REST client on every 5s tick.
func (a *Agent) kubeClient() (kubernetes.Interface, error) {
	a.kubeOnce.Do(func() {
		var cfg *rest.Config
		cfg, a.kubeErr = rest.InClusterConfig()
		if a.kubeErr != nil {
			a.kubeErr = fmt.Errorf("in-cluster config: %w", a.kubeErr)
			return
		}
		a.kube, a.kubeErr = kubernetes.NewForConfig(cfg)
	})
	return a.kube, a.kubeErr
}

// discover is the single discovery entry point. Every subsystem reads through
// snapshot(), which coalesces concurrent scans onto one result.
func (a *Agent) discover(ctx context.Context) (*ppu.Inventory, error) {
	opts := ppu.Options{
		ProcRoot:      a.cfg.ProcRoot,
		SysRoot:       a.cfg.SysRoot,
		DevRoot:       a.cfg.DevRoot,
		SMIPath:       a.cfg.SMIPath,
		LDLibraryPath: a.cfg.SDKLibPath,
		FactsPath:     a.cfg.FactsPath,
		SMITimeout:    5 * time.Second,
	}
	return ppu.Discover(ctx, opts)
}

// snapshot returns the most recent inventory, scanning at most once per
// snapshotTTL. The mutex is held across the scan so concurrent callers share
// one result instead of racing three filesystem walks.
func (a *Agent) snapshot(ctx context.Context) (*ppu.Inventory, error) {
	a.snapMu.Lock()
	defer a.snapMu.Unlock()

	if a.snap != nil && time.Since(a.snapAt) < snapshotTTL {
		return a.snap, a.snapErr
	}
	inv, err := a.discover(ctx)
	a.snap, a.snapErr, a.snapAt = inv, err, time.Now()
	return inv, err
}

// runDevicePlugin is the critical path: gate on preflight, then register.
func (a *Agent) runDevicePlugin(ctx context.Context) error {
	mgr := &deviceplugin.Manager{
		ResourceName:    a.cfg.ResourceName,
		DevicePluginDir: a.cfg.DevicePluginDir,
		DevRoot:         a.cfg.DevRoot,
		AllocateEnv:     a.cfg.AllocateEnv,
	}

	// The source function re-runs preflight on every poll. If the driver breaks
	// at runtime, the advertised list becomes empty instead of staying stale.
	source := func(ctx context.Context) ([]ppu.Device, error) {
		inv, err := a.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		report := validator.Preflight(inv, a.cfg.MinDriverVersion)
		if !report.OK() {
			a.setSubsystemError("device-plugin", report.FirstFailure())
			klog.Warningf("preflight failed, advertising no devices: %s", report.FirstFailure())
			a.patchCondition(ctx, false, "DriverMissing", report.FirstFailure())
			return nil, nil
		}
		a.clearSubsystemError("device-plugin")
		a.patchCondition(ctx, true, "PPUReady", "")
		return inv.Allocatable(), nil
	}

	return mgr.Run(ctx, source, a.cfg.ScanPeriod)
}

// runLabeler writes the gpu.* label family on every node.
func (a *Agent) runLabeler(ctx context.Context, kube kubernetes.Interface) error {
	if kube == nil {
		return fmt.Errorf("labeler requires a Kubernetes client")
	}
	p := &labeler.Patcher{
		Client:       kube,
		NodeName:     a.cfg.NodeName,
		Prefix:       a.cfg.LabelPrefix,
		FactsPath:    a.cfg.FactsPath,
		ResourceName: a.cfg.ResourceName,
	}

	return a.periodic(ctx, "labeler", func(ctx context.Context) error {
		inv, err := a.snapshot(ctx)
		if err != nil {
			return err
		}
		return p.Sync(ctx, inv)
	})
}

// runDriver is the watchdog that publishes gpu.ready and the PPUReady condition.
// It never installs anything: the KMD belongs to the provisioning image.
func (a *Agent) runDriver(ctx context.Context, kube kubernetes.Interface) error {
	if kube == nil {
		return fmt.Errorf("driver watchdog requires a Kubernetes client")
	}

	return a.periodic(ctx, "driver", func(ctx context.Context) error {
		inv, err := a.snapshot(ctx)
		if err != nil {
			return err
		}
		missing := validator.MissingModules(inv)
		report := validator.Preflight(inv, a.cfg.MinDriverVersion)
		ready := len(missing) == 0 && len(inv.Allocatable()) > 0 && report.OK()

		if err := labeler.PatchReady(ctx, kube, a.cfg.NodeName, a.cfg.LabelPrefix, ready, inv.DriverVersion); err != nil {
			return err
		}
		reason := "DriverReady"
		msg := ""
		if !ready {
			reason = "DriverMissing"
			if len(missing) > 0 {
				msg = "missing kernel modules: " + join(missing)
			} else {
				msg = report.FirstFailure()
			}
		}
		return labeler.PatchCondition(ctx, kube, a.cfg.NodeName, ready, reason, msg)
	})
}

// runExporterOnly serves /metrics without touching devices beyond discovery.
func (a *Agent) runExporterOnly(ctx context.Context) error {
	go a.serveMetrics(ctx)

	return a.periodic(ctx, "exporter", func(ctx context.Context) error {
		inv, err := a.snapshot(ctx)
		if err != nil {
			a.exp.Set(nil, a.errorsSnapshot(), err)
			return err
		}
		allocated, free := 0, len(inv.Allocatable())
		if kube, err := a.kubeClient(); err == nil && kube != nil {
			if n, err := nodealloc.AllocatedPPUs(ctx, kube, a.cfg.NodeName, a.cfg.ResourceName); err == nil {
				allocated = n
				free = len(inv.Allocatable()) - n
				if free < 0 {
					free = 0
				}
			} else {
				klog.V(4).Infof("count allocated PPUs: %v", err)
			}
		}
		a.exp.Set(inv, a.errorsSnapshot(), nil)
		a.exp.SetAllocation(allocated, free)
		return nil
	})
}

func (a *Agent) runTopology(ctx context.Context, kube kubernetes.Interface) error {
	if kube == nil {
		return fmt.Errorf("topology requires a Kubernetes client")
	}
	return a.periodic(ctx, "topology", func(ctx context.Context) error {
		inv, err := a.snapshot(ctx)
		if err != nil {
			return err
		}
		if len(inv.Allocatable()) == 0 {
			return nil
		}
		return topology.Annotate(ctx, kube, a.cfg.NodeName, a.cfg.LabelPrefix, inv)
	})
}

// runAll is the default DaemonSet mode: device plugin plus exporter plus
// topology. The labeler is deliberately not included — it must also run on
// nodes without cards, which is a different scheduling domain.
func (a *Agent) runAll(ctx context.Context, kube kubernetes.Interface) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	// Sized for the three subsystem goroutines; a panic in one sends exactly
	// one error, and the first error cancels the rest.
	errCh := make(chan error, 3)

	start := func(name string, fn func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					err := fmt.Errorf("%s: panic: %v", name, r)
					a.setSubsystemError(name, err.Error())
					klog.Errorf("%v", err)
					select {
					case errCh <- err:
					default:
					}
					cancel()
				}
			}()
			if err := fn(ctx); err != nil && ctx.Err() == nil {
				a.setSubsystemError(name, err.Error())
				select {
				case errCh <- fmt.Errorf("%s: %w", name, err):
				default:
				}
				// A subsystem failure is not safe to ignore: the device
				// plugin may be serving a stale inventory. Cancel the group
				// so the pod restarts and re-runs preflight from scratch.
				cancel()
			}
		}()
	}

	start("device-plugin", a.runDevicePlugin)
	start("exporter", a.runExporterOnly)
	if kube != nil {
		start("topology", func(ctx context.Context) error { return a.runTopology(ctx, kube) })
	} else {
		klog.Warning("skipping topology: no Kubernetes client")
	}

	wg.Wait()
	close(errCh)
	var first error
	for err := range errCh {
		if first == nil {
			first = err
		}
	}
	return first
}

// runValidator executes the pre-flight rules and exits. Used as the post-deploy
// Job's entrypoint and by `ppu-doctor` style manual runs.
func (a *Agent) runValidator(ctx context.Context) error {
	inv, err := a.snapshot(ctx)
	if err != nil {
		return err
	}
	report := validator.Preflight(inv, a.cfg.MinDriverVersion)
	klog.Infof("validation report: ok=%v checks=%d", report.OK(), len(report.Checks))
	for _, c := range report.Checks {
		state := "PASS"
		if !c.OK {
			state = "FAIL"
			if !c.Blocking {
				state = "WARN"
			}
		}
		klog.Infof("  [%s] %-24s %s", state, c.Name, c.Detail)
	}
	if !report.OK() {
		return fmt.Errorf("validation failed: %s", report.FirstFailure())
	}
	return nil
}

// periodic runs fn on a ticker, reporting errors without exiting.
func (a *Agent) periodic(ctx context.Context, name string, fn func(context.Context) error) error {
	ticker := time.NewTicker(a.cfg.ScanPeriod)
	defer ticker.Stop()

	if err := fn(ctx); err != nil {
		a.setSubsystemError(name, err.Error())
		klog.Errorf("%s: %v", name, err)
	} else {
		a.clearSubsystemError(name)
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := fn(ctx); err != nil {
				a.setSubsystemError(name, err.Error())
				klog.Errorf("%s: %v", name, err)
			} else {
				a.clearSubsystemError(name)
			}
		}
	}
}

func (a *Agent) serveMetrics(ctx context.Context) {
	if a.cfg.MetricsAddr == "" {
		return
	}
	srv := &http.Server{
		Addr:              a.cfg.MetricsAddr,
		Handler:           a.exp.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	klog.Infof("metrics listening on %s", a.cfg.MetricsAddr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		klog.Errorf("metrics server: %v", err)
	}
}

// patchCondition publishes PPUReady, throttled to conditionInterval. The
// device plugin mode may run without a client (kubelet-only smoke tests), so
// conditions are best-effort.
func (a *Agent) patchCondition(ctx context.Context, ready bool, reason, message string) {
	kube, err := a.kubeClient()
	if err != nil || kube == nil {
		return
	}

	a.condMu.Lock()
	if !a.condAt.IsZero() && a.condReady == ready && a.condReason == reason &&
		time.Since(a.condAt) < conditionInterval {
		a.condMu.Unlock()
		return
	}
	a.condReady, a.condReason, a.condAt = ready, reason, time.Now()
	a.condMu.Unlock()

	if err := labeler.PatchCondition(ctx, kube, a.cfg.NodeName, ready, reason, message); err != nil {
		klog.V(4).Infof("patch condition: %v", err)
	}
}

func (a *Agent) setSubsystemError(name, msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.subsystemErrors[name] = msg
}

func (a *Agent) clearSubsystemError(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.subsystemErrors, name)
}

func (a *Agent) errorsSnapshot() map[string]string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]string, len(a.subsystemErrors))
	for k, v := range a.subsystemErrors {
		out[k] = v
	}
	return out
}

func join(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}

// resolveSMIPath accepts an SDK root (/opt/PPU_SDK), the ppu-smi tool
// directory, or the ppu-smi binary itself. The real M890P SDK ships the
// binary at /opt/PPU_SDK/ppu-smi/bin/ppu-smi, while the upstream plugin
// expects /usr/local/PPU_SDK/bin/ppu-smi; both layouts are searched. An empty
// value disables SDK enrichment.
func resolveSMIPath(p string) string {
	p = filepath.Clean(p)
	if p == "." || p == "" {
		return ""
	}
	// A file is the binary itself.
	if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
		return p
	}
	candidates := []string{
		filepath.Join(p, "bin", "ppu-smi"),
		filepath.Join(p, "ppu-smi", "bin", "ppu-smi"),
		filepath.Join(p, "ppu-smi"),
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c
		}
	}
	// A path that does not exist is almost always a host path mounted at the
	// same location; do not silently drop it. If it is already the binary
	// name, use it as-is.
	if filepath.Base(p) == "ppu-smi" {
		return p
	}
	// Return the most likely path so QuerySMI logs a clear "ppu-smi
	// unavailable" warning instead of silently disabling metrics.
	return filepath.Join(p, "bin", "ppu-smi")
}
