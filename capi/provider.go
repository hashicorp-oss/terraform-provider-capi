// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// Ensure capiProvider satisfies various provider interfaces.
var (
	_ provider.Provider                       = &capiProvider{}
	_ provider.ProviderWithFunctions          = &capiProvider{}
	_ provider.ProviderWithEphemeralResources = &capiProvider{}
	_ provider.ProviderWithActions            = &capiProvider{}
)

// capiProvider defines the provider implementation.
type capiProvider struct {
	// version is set to the provider version on release, "dev" when the
	// provider is built and ran locally, and "test" when running acceptance
	// testing.
	version string
}

func (p *capiProvider) Metadata(
	ctx context.Context,
	req provider.MetadataRequest,
	resp *provider.MetadataResponse,
) {
	resp.TypeName = "capi"
	resp.Version = p.version
}

func (p *capiProvider) Schema(
	ctx context.Context,
	req provider.SchemaRequest,
	resp *provider.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages Cluster API clusters through clusterctl's own libraries. The provider block names no cluster: `capi_cluster` names its management cluster (or stands one up and pivots into it), and every other resource builds from a `capi_cluster` through `cluster = capi_cluster.<name>.ref`.",
	}
}

func (p *capiProvider) Configure(
	ctx context.Context,
	req provider.ConfigureRequest,
	resp *provider.ConfigureResponse,
) {
	pd := &providerData{}
	resp.DataSourceData = pd
	resp.ResourceData = pd
	resp.EphemeralResourceData = pd
	resp.ActionData = pd
}

func (p *capiProvider) Resources(ctx context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewClusterResource,
		NewObjectResource,
		NewMachineDeploymentResource,
		NewNodePoolResource,
		NewMachineHealthCheckResource,
		NewHelmChartProxyResource,
		NewClusterResourceSetResource,
		NewHardwareResource,
	}
}

func (p *capiProvider) EphemeralResources(
	ctx context.Context,
) []func() ephemeral.EphemeralResource {
	return []func() ephemeral.EphemeralResource{
		NewKubeconfigEphemeralResource,
		NewClusterSecretEphemeralResource,
	}
}

func (p *capiProvider) DataSources(ctx context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewClusterDataSource,
		NewProviderComponentsDataSource,
	}
}

func (p *capiProvider) Functions(ctx context.Context) []func() function.Function {
	return []func() function.Function{}
}

func (p *capiProvider) Actions(ctx context.Context) []func() action.Action {
	return []func() action.Action{
		NewPauseAction,
		NewResumeAction,
		NewRolloutRestartAction,
		NewRemediateMachineAction,
		NewMoveAction,
	}
}

func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &capiProvider{
			version: version,
		}
	}
}
