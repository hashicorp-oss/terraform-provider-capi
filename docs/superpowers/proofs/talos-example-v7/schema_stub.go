//go:build ignore

// A schema-only stand-in for the capi provider's v7 surface, as the talos
// example assumes it (docs/superpowers/specs/2026-12-03-talos-example-v7-plan.md):
// enough for terraform validate and terraform test with mock providers. Every
// operation is a no-op; nothing here talks to a cluster. Delete it once the v7
// provider is built: its schema is what the example is then tested against.
//
// Built from the repository root (README.md in this directory):
//
//	go build -o <dir>/terraform-provider-capi ./docs/superpowers/proofs/talos-example-v7/schema_stub.go
package main

import (
	"context"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	eschema "github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	pschema "github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type attrs = map[string]schema.Attribute

func str() schema.Attribute     { return schema.StringAttribute{Optional: true} }
func reqStr() schema.Attribute  { return schema.StringAttribute{Required: true} }
func num() schema.Attribute     { return schema.NumberAttribute{Optional: true} }
func boolean() schema.Attribute { return schema.BoolAttribute{Optional: true} }
func strs() schema.Attribute {
	return schema.ListAttribute{Optional: true, ElementType: types.StringType}
}
func compStr() schema.Attribute { return schema.StringAttribute{Computed: true} }
func obj(a attrs) schema.Attribute {
	return schema.SingleNestedAttribute{Optional: true, Attributes: a}
}

func reqObj(a attrs) schema.Attribute {
	return schema.SingleNestedAttribute{Required: true, Attributes: a}
}

func mapOf(a attrs) schema.Attribute {
	return schema.MapNestedAttribute{
		Optional:     true,
		NestedObject: schema.NestedAttributeObject{Attributes: a},
	}
}

func listOf(a attrs) schema.Attribute {
	return schema.ListNestedAttribute{
		Optional:     true,
		NestedObject: schema.NestedAttributeObject{Attributes: a},
	}
}

func bmc() attrs {
	return attrs{
		"host":         reqStr(),
		"port":         num(),
		"protocol":     str(),
		"insecure_tls": boolean(),
		"boot_mode":    str(),
		"username":     str(),
		"password_wo": schema.StringAttribute{
			Optional:  true,
			Sensitive: true,
			WriteOnly: true,
		},
		"credentials_version": num(),
	}
}

func machine(named bool) attrs {
	a := attrs{
		"mac": reqStr(), "ip": str(), "ipxe_binary": str(), "disk": str(), "arch": str(),
		"variant": str(), "bmc": obj(bmc()),
	}
	if named {
		a["name"] = reqStr()
	}
	return a
}

func image() attrs {
	return attrs{
		"extensions": strs(), "extra_kernel_args": strs(), "bootloader": str(),
		"overlay": obj(attrs{"name": reqStr(), "image": reqStr()}),
	}
}

func healthCheck() attrs {
	return attrs{
		"node_startup_timeout": str(),
		"unhealthy_timeout":    str(),
		"remediation": obj(
			attrs{"enabled": boolean(), "max_unhealthy": num(), "max_in_flight": num()},
		),
	}
}

func deletion() attrs { return attrs{"drain_timeout": str(), "volume_detach_timeout": str()} }

func timeouts() schema.Attribute {
	return obj(attrs{"create": str(), "update": str(), "delete": str()})
}

func refAttrs() map[string]attr {
	return map[string]attr{
		"name":           {},
		"namespace":      {},
		"endpoint":       {},
		"ca_certificate": {},
		"token":          {sensitive: true},
	}
}

type attr struct{ sensitive bool }

func refSchema(required bool) schema.Attribute {
	a := attrs{}
	for k, v := range refAttrs() {
		if required {
			a[k] = schema.StringAttribute{Optional: true, Sensitive: v.sensitive}
		} else {
			a[k] = schema.StringAttribute{Computed: true, Sensitive: v.sensitive}
		}
	}
	if required {
		return schema.SingleNestedAttribute{Required: true, Attributes: a}
	}
	return schema.SingleNestedAttribute{Computed: true, Attributes: a}
}

func clusterSchema() schema.Schema {
	return schema.Schema{Attributes: attrs{
		"id":                 compStr(),
		"name":               reqStr(),
		"namespace":          str(),
		"kubernetes_version": str(),
		"stack": reqObj(attrs{
			"tinkerbell_talos": obj(attrs{
				"talos": obj(
					attrs{"version": str(), "image": obj(image()), "config_patches": strs()},
				),
				"tinkerbell": obj(
					attrs{
						"address": str(),
						"actions": obj(attrs{"repository": str(), "tag": str()}),
					},
				),
			}),
			"docker_kubeadm": obj(attrs{}),
		}),
		"network": obj(attrs{
			"endpoint": obj(attrs{"host": reqStr(), "port": num()}),
			"pods":     strs(), "services": strs(),
			"nodes": obj(attrs{
				"prefix": num(), "gateway": str(), "nameservers": strs(),
				"routes": listOf(attrs{"destination": reqStr(), "gateway": reqStr()}),
			}),
		}),
		"addresses": obj(attrs{
			"pool":  obj(attrs{"api_group": reqStr(), "kind": reqStr(), "name": reqStr()}),
			"range": obj(attrs{"start": reqStr(), "end": reqStr()}),
		}),
		"cni": obj(
			attrs{"cilium": obj(attrs{"version": reqStr(), "repository": str(), "values": str()})},
		),
		"control_plane": reqObj(attrs{
			"machines": mapOf(machine(false)), "replicas": num(),
			"rollout":      obj(attrs{"strategy": str()}),
			"health_check": obj(healthCheck()), "deletion": obj(deletion()),
		}),
		// The v6 provider-map shape (management.providers); design §5.1 says
		// "versions per role", which does not cover fetch URLs and feature gates.
		"providers": schema.DynamicAttribute{Optional: true},
		"management": obj(
			attrs{
				"cluster": obj(
					attrs{
						"name":           str(),
						"namespace":      str(),
						"endpoint":       str(),
						"ca_certificate": str(),
						"token":          schema.StringAttribute{Optional: true, Sensitive: true},
					},
				),
			},
		),
		"bootstrap": obj(attrs{
			"on_failure": str(),
			"coreos": obj(attrs{
				"machine": obj(machine(true)),
				"address": str(),
				"iso":     obj(attrs{"url": reqStr(), "sha256": str(), "output": str()}),
				"upload":  boolean(),
				"serve":   obj(attrs{"listen": reqStr(), "url": reqStr()}),
				"boot": obj(
					attrs{"method": str(), "device": str(), "timeout": str(), "attempts": num()},
				),
				"ignition":  str(),
				"workloads": listOf(attrs{"namespace": reqStr(), "selector": reqStr()}),
			}),
		}),
		"manifests": obj(attrs{
			"management": strs(),
			"secrets": schema.ListAttribute{
				Optional:    true,
				Sensitive:   true,
				ElementType: types.StringType,
			},
		}),
		"overrides":           schema.DynamicAttribute{Optional: true},
		"deletion_protection": boolean(),
		"timeouts":            timeouts(),
		"endpoint":            compStr(),
		"ca_certificate":      compStr(),
		"phase":               compStr(),
		"ref":                 refSchema(false),
		"provider_secrets": schema.MapAttribute{
			Computed:    true,
			Sensitive:   true,
			ElementType: types.StringType,
		},
	}}
}

func poolSchema() schema.Schema {
	return schema.Schema{Attributes: attrs{
		"id": compStr(), "cluster": refSchema(true), "name": reqStr(), "class": str(),
		"variant": str(), "allow_discovered": boolean(), "machines": mapOf(machine(false)),
		"talos":    obj(attrs{"image": obj(image()), "config_patches": strs()}),
		"replicas": num(), "autoscaling": obj(attrs{"min": num(), "max": num()}),
		"rollout":      obj(attrs{"strategy": str(), "max_surge": num(), "max_unavailable": num()}),
		"health_check": obj(healthCheck()), "deletion": obj(deletion()),
		"overrides": schema.DynamicAttribute{Optional: true}, "timeouts": timeouts(),
		"object_name": compStr(),
	}}
}

type res struct {
	name   string
	schema schema.Schema
}

func (r *res) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_" + r.name
}

func (r *res) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = r.schema
}

func (r *res) Create(_ context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	resp.State.Raw = req.Plan.Raw
}
func (r *res) Read(context.Context, resource.ReadRequest, *resource.ReadResponse) {}
func (r *res) Update(_ context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.State.Raw = req.Plan.Raw
}
func (r *res) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {}

type kubeconfig struct{}

func (kubeconfig) Metadata(
	_ context.Context,
	req ephemeral.MetadataRequest,
	resp *ephemeral.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_kubeconfig"
}

func (kubeconfig) Schema(
	_ context.Context,
	_ ephemeral.SchemaRequest,
	resp *ephemeral.SchemaResponse,
) {
	ref := map[string]eschema.Attribute{}
	for k, v := range refAttrs() {
		ref[k] = eschema.StringAttribute{Optional: true, Sensitive: v.sensitive}
	}
	out := func() eschema.Attribute { return eschema.StringAttribute{Computed: true, Sensitive: true} }
	resp.Schema = eschema.Schema{Attributes: map[string]eschema.Attribute{
		"cluster":                eschema.SingleNestedAttribute{Required: true, Attributes: ref},
		"host":                   eschema.StringAttribute{Computed: true},
		"cluster_ca_certificate": out(),
		"client_certificate":     out(),
		"client_key":             out(),
		"token":                  out(),
		"kubeconfig":             out(),
	}}
}
func (kubeconfig) Open(context.Context, ephemeral.OpenRequest, *ephemeral.OpenResponse) {}

// capi_cluster_secret: the <name>-<purpose> Secret, read through the ref's token.
type clusterSecret struct{}

func (clusterSecret) Metadata(
	_ context.Context,
	req ephemeral.MetadataRequest,
	resp *ephemeral.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_cluster_secret"
}

func (clusterSecret) Schema(
	_ context.Context,
	_ ephemeral.SchemaRequest,
	resp *ephemeral.SchemaResponse,
) {
	ref := map[string]eschema.Attribute{}
	for k, v := range refAttrs() {
		ref[k] = eschema.StringAttribute{Optional: true, Sensitive: v.sensitive}
	}
	resp.Schema = eschema.Schema{Attributes: map[string]eschema.Attribute{
		"cluster": eschema.SingleNestedAttribute{Required: true, Attributes: ref},
		"purpose": eschema.StringAttribute{Required: true},
		"name":    eschema.StringAttribute{Computed: true},
		"type":    eschema.StringAttribute{Computed: true},
		"data": eschema.MapAttribute{
			Computed:    true,
			Sensitive:   true,
			ElementType: types.StringType,
		},
	}}
}
func (clusterSecret) Open(context.Context, ephemeral.OpenRequest, *ephemeral.OpenResponse) {}

type prov struct{}

func (prov) Metadata(
	_ context.Context,
	_ provider.MetadataRequest,
	resp *provider.MetadataResponse,
) {
	resp.TypeName = "capi"
}

func (prov) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = pschema.Schema{}
}
func (prov) Configure(context.Context, provider.ConfigureRequest, *provider.ConfigureResponse) {}
func (prov) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		func() resource.Resource { return &res{"cluster", clusterSchema()} },
		func() resource.Resource { return &res{"node_pool", poolSchema()} },
	}
}
func (prov) DataSources(context.Context) []func() datasource.DataSource { return nil }
func (prov) EphemeralResources(context.Context) []func() ephemeral.EphemeralResource {
	return []func() ephemeral.EphemeralResource{
		func() ephemeral.EphemeralResource { return kubeconfig{} },
		func() ephemeral.EphemeralResource { return clusterSecret{} },
	}
}

var _ provider.ProviderWithEphemeralResources = prov{}

func main() {
	if err := providerserver.Serve(context.Background(), func() provider.Provider { return prov{} },
		providerserver.ServeOpts{Address: "registry.terraform.io/hashicorp-oss/capi"}); err != nil {
		log.Fatal(err)
	}
}
