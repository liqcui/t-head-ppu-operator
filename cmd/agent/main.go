// Command ppu-agent is the node-side binary. One image, several modes.
//
// Why a single binary: the device plugin, the labeler, the exporter and the
// topology reporter all need the same device inventory. Splitting them into
// separate images means four copies of the discovery code and four numbers that
// disagree after a hot-plug. See docs/decisions/0003-single-agent-binary.md.
package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"k8s.io/klog/v2"

	"github.com/liqcui/t-head-gpu-operator/internal/agent"
)

// stringSliceFlag collects a repeatable flag, e.g. --allocate-env=A={INDICES}.
type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }

func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func main() {
	cfg := agent.DefaultConfig()

	mode := flag.String("mode", string(agent.ModeAll),
		"subsystem set: all|device-plugin|labeler|driver|exporter|topology|validator")
	flag.StringVar(&cfg.NodeName, "node-name", "", "node name; defaults to $NODE_NAME then hostname")
	flag.StringVar(&cfg.LabelPrefix, "label-prefix", cfg.LabelPrefix, "prefix for the ppu.alibabacloud.com/gpu.* label family")
	flag.StringVar(&cfg.ResourceName, "resource-name", cfg.ResourceName, "extended resource name reported to kubelet")
	flag.StringVar(&cfg.DevicePluginDir, "kubelet-device-plugin-path", cfg.DevicePluginDir, "kubelet --device-plugin-dir")
	flag.StringVar(&cfg.DevRoot, "dev-root", cfg.DevRoot, "host /dev as seen in this container")
	flag.StringVar(&cfg.SysRoot, "sys-root", cfg.SysRoot, "host /sys as seen in this container")
	flag.StringVar(&cfg.ProcRoot, "proc-root", cfg.ProcRoot, "host /proc as seen in this container")
	flag.StringVar(&cfg.SMIPath, "sdk-path", "", "PPU SDK root (e.g. /opt/PPU_SDK) or the ppu-smi binary; empty disables SDK-based enrichment")
	flag.StringVar(&cfg.SDKLibPath, "sdk-lib-path", "", "colon-separated directories prepended to LD_LIBRARY_PATH for ppu-smi; empty auto-derives from --sdk-path")
	flag.StringVar(&cfg.FactsPath, "facts-path", cfg.FactsPath, "optional JSON file with static node facts")
	flag.StringVar(&cfg.MinDriverVersion, "min-driver-version", "", "reject nodes whose KMD version is older than this")
	flag.StringVar(&cfg.MetricsAddr, "metrics-addr", cfg.MetricsAddr, "listen address for /metrics; empty disables the server")
	flag.StringVar(&cfg.MetricsConfig, "metrics-config", "", "optional CSV whitelist for the built-in exporter (first column = metric family)")
	flag.DurationVar(&cfg.ScanPeriod, "scan-period", cfg.ScanPeriod, "device rescan interval")

	var allocateEnv stringSliceFlag
	flag.Var(&allocateEnv, "allocate-env",
		"env var injected at Allocate time; {INDICES} and {UUIDS} are expanded; repeatable")

	klog.InitFlags(nil)
	flag.Parse()

	cfg.Mode = agent.Mode(*mode)
	cfg.AllocateEnv = allocateEnv
	if cfg.NodeName == "" {
		cfg.NodeName = os.Getenv("NODE_NAME")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	a := agent.New(cfg)
	if err := a.Run(ctx); err != nil {
		klog.Errorf("agent exited: %v", err)
		os.Exit(1)
	}
}
