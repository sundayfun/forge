package main

import (
	"flag"
	"os"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	"github.com/sundayfun/forge/controller/internal/controllers"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func main() {
	var metricsAddr string
	var probeAddr string
	var leaderElect bool
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "address for controller metrics")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "address for health probes")
	flag.BoolVar(&leaderElect, "leader-elect", false, "enable leader election")
	opts := zap.Options{Development: true}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(forgev1alpha1.AddToScheme(scheme))

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       "controller.forge.sunday.fun",
	})
	if err != nil {
		ctrl.Log.Error(err, "create manager")
		os.Exit(1)
	}
	cfg := controllers.ConfigFromEnv()
	reconcilers := []interface{ SetupWithManager(ctrl.Manager) error }{
		&controllers.TenantReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme()},
		&controllers.GPUNodeReconciler{Client: mgr.GetClient()},
		&controllers.InferenceProfileReconciler{Client: mgr.GetClient()},
		&controllers.WorkloadClusterReconciler{Client: mgr.GetClient(), Config: cfg},
		&controllers.NodePoolReconciler{Client: mgr.GetClient(), Config: cfg},
		&controllers.TrainingRunReconciler{Client: mgr.GetClient(), Config: cfg},
		&controllers.ModelDeploymentReconciler{Client: mgr.GetClient(), Config: cfg},
	}
	for _, reconciler := range reconcilers {
		if err := reconciler.SetupWithManager(mgr); err != nil {
			ctrl.Log.Error(err, "setup reconciler")
			os.Exit(1)
		}
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		ctrl.Log.Error(err, "register health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		ctrl.Log.Error(err, "register ready check")
		os.Exit(1)
	}
	ctrl.Log.Info("starting Forge controller", "workloadClusterBackend", cfg.WorkloadClusterBackend)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		ctrl.Log.Error(err, "run manager")
		os.Exit(1)
	}
}
