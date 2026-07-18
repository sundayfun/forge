package main

import (
	"flag"
	"os"

	infrav1 "github.com/sunday/forge/capi-provider/api/v1alpha1"
	"github.com/sunday/forge/host-provider/internal/agentserver"
	"github.com/sunday/forge/host-provider/internal/controllers"
	"github.com/sunday/forge/host-provider/internal/driver"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func main() {
	var agentAddress string
	flag.StringVar(&agentAddress, "agent-address", ":18090", "host agent HTTPS address")
	opts := zap.Options{Development: true}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(infrav1.AddToScheme(scheme))
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}, LeaderElection: false})
	if err != nil {
		ctrl.Log.Error(err, "create manager")
		os.Exit(1)
	}
	agent, err := agentserver.New(mgr.GetClient(), agentAddress)
	if err != nil {
		ctrl.Log.Error(err, "create agent server")
		os.Exit(1)
	}
	reconcilers := []interface{ SetupWithManager(ctrl.Manager) error }{&controllers.HostProvisionReconciler{Client: mgr.GetClient(), Driver: driver.NewLima(), HostClassRef: "lima", AgentEndpoint: "https://host.lima.internal:18090", AgentCA: agent.CA()}, controllers.NewHostEndpointReconciler(mgr.GetClient())}
	for _, reconciler := range reconcilers {
		if err := reconciler.SetupWithManager(mgr); err != nil {
			ctrl.Log.Error(err, "setup reconciler")
			os.Exit(1)
		}
	}
	ctx := ctrl.SetupSignalHandler()
	go func() {
		if err := agent.Start(ctx); err != nil {
			ctrl.Log.Error(err, "agent server stopped")
		}
	}()
	if err := mgr.Start(ctx); err != nil {
		ctrl.Log.Error(err, "run manager")
		os.Exit(1)
	}
}
