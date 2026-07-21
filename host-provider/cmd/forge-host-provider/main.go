package main

import (
	"context"
	"flag"
	"net/http"
	"os"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	"github.com/sundayfun/forge/host-provider/internal/agentserver"
	"github.com/sundayfun/forge/host-provider/internal/controllers"
	"github.com/sundayfun/forge/host-provider/internal/driver"
	"github.com/sundayfun/forge/host-provider/internal/pki"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func main() {
	var mode, agentAddress, metricsAddress, probeAddress, namespace, serviceName string
	var leaderElect bool
	flag.StringVar(&mode, "mode", "lima", "provider mode: lima or baremetal")
	flag.StringVar(&agentAddress, "agent-address", ":18090", "host agent HTTPS address")
	flag.StringVar(&metricsAddress, "metrics-bind-address", "0", "metrics address")
	flag.StringVar(&probeAddress, "health-probe-bind-address", "0", "health probe address")
	flag.StringVar(&namespace, "system-namespace", env("FORGE_SYSTEM_NAMESPACE", "forge-system"), "namespace for provider state")
	flag.StringVar(&serviceName, "agent-service-name", env("FORGE_AGENT_SERVICE_NAME", "forge-host-provider"), "agent API Service name")
	flag.BoolVar(&leaderElect, "leader-elect", false, "enable leader election")
	opts := zap.Options{Development: true}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(infrav1.AddToScheme(scheme))
	utilruntime.Must(forgev1alpha1.AddToScheme(scheme))
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: metricsAddress}, HealthProbeBindAddress: probeAddress, LeaderElection: leaderElect, LeaderElectionID: "host-provider.forge.sunday.fun"})
	if err != nil {
		ctrl.Log.Error(err, "create manager")
		os.Exit(1)
	}
	ctx := ctrl.SetupSignalHandler()
	var startAgent func(context.Context) error
	var reconcilers []interface{ SetupWithManager(ctrl.Manager) error }
	switch mode {
	case "lima":
		agent, err := agentserver.New(mgr.GetClient(), agentAddress)
		if err != nil {
			ctrl.Log.Error(err, "create Lima agent server")
			os.Exit(1)
		}
		startAgent = agent.Start
		reconcilers = []interface{ SetupWithManager(ctrl.Manager) error }{&controllers.HostProvisionReconciler{Client: mgr.GetClient(), Driver: driver.NewLima(), HostClassRef: "lima", AgentEndpoint: "https://host.lima.internal:18090", AgentCA: agent.CA()}, controllers.NewHostEndpointReconciler(mgr.GetClient())}
	case "baremetal":
		directClient, err := client.New(mgr.GetConfig(), client.Options{Scheme: scheme})
		if err != nil {
			ctrl.Log.Error(err, "create direct PKI client")
			os.Exit(1)
		}
		authority := pki.NewManager(directClient, namespace, serviceName)
		if err := authority.Ensure(ctx); err != nil {
			ctrl.Log.Error(err, "initialize bare-metal agent PKI")
			os.Exit(1)
		}
		agent := agentserver.NewBareMetal(mgr.GetClient(), agentAddress, namespace, authority)
		startAgent = agent.Start
		go authority.Start(ctx)
		reconcilers = []interface{ SetupWithManager(ctrl.Manager) error }{&controllers.BareMetalHostProvisionReconciler{Client: mgr.GetClient(), Drainer: &controllers.KubernetesDrainer{Client: mgr.GetClient()}}}
	default:
		ctrl.Log.Error(nil, "unsupported provider mode", "mode", mode)
		os.Exit(2)
	}
	for _, reconciler := range reconcilers {
		if err := reconciler.SetupWithManager(mgr); err != nil {
			ctrl.Log.Error(err, "setup reconciler")
			os.Exit(1)
		}
	}
	_ = mgr.AddHealthzCheck("healthz", healthz.Ping)
	_ = mgr.AddReadyzCheck("readyz", healthz.Ping)
	go func() {
		if err := startAgent(ctx); err != nil && err != http.ErrServerClosed {
			ctrl.Log.Error(err, "agent server stopped")
		}
	}()
	if err := mgr.Start(ctx); err != nil {
		ctrl.Log.Error(err, "run manager")
		os.Exit(1)
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
