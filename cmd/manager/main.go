// Command t-head-gpu-operator is the control plane: it renders and reconciles
// the PPUClusterPolicy, aggregates node facts, and reports per-component state.
//
// It has no privileged access and no hostPath. Everything that touches hardware
// lives in the agent DaemonSet.
package main

import (
	"flag"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	ppuv1alpha1 "github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
	"github.com/liqcui/t-head-gpu-operator/internal/controller"
	"github.com/liqcui/t-head-gpu-operator/internal/version"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(ppuv1alpha1.AddToScheme(scheme))
}

func main() {
	var (
		metricsAddr = flag.String("metrics-addr", ":8080", "address for the operator's own metrics endpoint")
		probeAddr   = flag.String("health-probe-addr", ":8081", "address for liveness/readiness probes")
		leaderElect = flag.Bool("leader-elect", true, "enable leader election (recommended with 2 replicas)")
		image       = flag.String("agent-image", "harbor.isuanova.com/t-head/ppu/t-head-gpu-agent:v0.1.9", "default image for agent components")
		nfdImage    = flag.String("nfd-image", "registry.k8s.io/nfd/node-feature-discovery:v0.16.4", "default NFD image")
		defaultNS   = flag.String("namespace", "thead-operator", "namespace the operator installs components into")
		showVersion = flag.Bool("version", false, "print version and exit")
	)

	klog.InitFlags(nil)
	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	if *showVersion {
		klog.Infof("%s", version.String())
		os.Exit(0)
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog := ctrl.Log.WithName("setup")
	setupLog.Info("starting", "version", version.String())

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: *metricsAddr},
		HealthProbeBindAddress: *probeAddr,
		LeaderElection:         *leaderElect,
		LeaderElectionID:       "t-head-gpu-operator.ppu.alibabacloud.com",
	})
	if err != nil {
		setupLog.Error(err, "unable to create manager")
		os.Exit(1)
	}

	reconciler := &controller.PolicyReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		Recorder:   mgr.GetEventRecorderFor("ppu-operator"),
		Namespace:  *defaultNS,
		AgentImage: *image,
		NFDImage:   *nfdImage,
		Version:    version.Version,
	}
	if err := reconciler.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "PPUClusterPolicy")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
