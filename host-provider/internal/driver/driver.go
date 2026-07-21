package driver

import (
	"context"

	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
)

type Host struct {
	ProviderID string
	Addresses  []infrav1.MachineAddress
}

type Request struct {
	Name          string
	ProvisionRef  string
	Resources     infrav1.MachineResources
	BootstrapData []byte
	AgentEndpoint string
	AgentToken    string
	AgentCA       []byte
}

type Driver interface {
	Ensure(context.Context, Request) (Host, error)
	Delete(context.Context, string) error
}
