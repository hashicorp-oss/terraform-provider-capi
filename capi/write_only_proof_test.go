// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
)

// Proof S3 (docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md
// §11): a write-only BMC password inside a map nested attribute, the shape
// v7's `machines` = name => { bmc = { password_wo, credentials_version } }
// takes. The resource below exists for this test only.

func TestProof_WriteOnlyInsideMapNestedAttribute(t *testing.T) {
	passwordPath := tfjsonpath.New("machines").AtMapKey("a").AtMapKey("bmc").AtMapKey("password_wo")
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{
			tfversion.SkipBelow(tfversion.Version1_11_0),
		},
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"capi": providerserver.NewProtocol6WithError(proofProvider{}),
		},
		Steps: []resource.TestStep{
			{
				Config: proofWriteOnlyConfig("first", 1),
				Check:  func(*terraform.State) error { return expectSeen("a", "first") },
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(
						"capi_proof_write_only.p",
						passwordPath,
						knownvalue.Null(),
					),
				},
			},
			{
				// A new credentials_version plans the update that re-sends the password.
				Config: proofWriteOnlyConfig("second", 2),
				Check:  func(*terraform.State) error { return expectSeen("a", "second") },
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(
						"capi_proof_write_only.p",
						plancheck.ResourceActionUpdate,
					),
					plancheck.ExpectKnownValue(
						"capi_proof_write_only.p",
						passwordPath,
						knownvalue.Null(),
					),
				}},
			},
			{
				// A password change alone plans nothing: Terraform never compares write-only values.
				Config: proofWriteOnlyConfig("third", 2),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}

func proofWriteOnlyConfig(password string, version int) string {
	return fmt.Sprintf(`
resource "capi_proof_write_only" "p" {
  machines = {
    a = { bmc = { host = "bmc.example", password_wo = %q, credentials_version = %d } }
  }
}
`, password, version)
}

// proofSeenPasswords is what Create and Update read from the configuration,
// by machine.
var (
	proofSeenMu        sync.Mutex
	proofSeenPasswords = map[string]string{}
)

func expectSeen(machine, want string) error {
	proofSeenMu.Lock()
	defer proofSeenMu.Unlock()
	if got := proofSeenPasswords[machine]; got != want {
		return fmt.Errorf(
			"machine %s: the resource read password %q from the configuration, want %q",
			machine,
			got,
			want,
		)
	}
	return nil
}

type proofProvider struct{}

func (proofProvider) Metadata(
	_ context.Context,
	_ provider.MetadataRequest,
	resp *provider.MetadataResponse,
) {
	resp.TypeName = "capi"
}

func (proofProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (proofProvider) Configure(
	context.Context,
	provider.ConfigureRequest,
	*provider.ConfigureResponse,
) {
}

func (proofProvider) Resources(context.Context) []func() fwresource.Resource {
	return []func() fwresource.Resource{
		func() fwresource.Resource { return proofWriteOnlyResource{} },
	}
}

func (proofProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }

type proofWriteOnlyResource struct{}

type proofWriteOnlyModel struct {
	ID       types.String                 `tfsdk:"id"`
	Machines map[string]proofMachineModel `tfsdk:"machines"`
}

type proofMachineModel struct {
	BMC proofBMCModel `tfsdk:"bmc"`
}

type proofBMCModel struct {
	Host               types.String `tfsdk:"host"`
	PasswordWO         types.String `tfsdk:"password_wo"`
	CredentialsVersion types.Int64  `tfsdk:"credentials_version"`
}

func (proofWriteOnlyResource) Metadata(
	_ context.Context,
	req fwresource.MetadataRequest,
	resp *fwresource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_proof_write_only"
}

func (proofWriteOnlyResource) Schema(
	_ context.Context,
	_ fwresource.SchemaRequest,
	resp *fwresource.SchemaResponse,
) {
	resp.Schema = schema.Schema{Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{
			Computed:      true,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
		"machines": schema.MapNestedAttribute{
			Required: true,
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"bmc": schema.SingleNestedAttribute{
					Required: true,
					Attributes: map[string]schema.Attribute{
						"host": schema.StringAttribute{Required: true},
						"password_wo": schema.StringAttribute{
							Optional:  true,
							WriteOnly: true,
							Sensitive: true,
						},
						"credentials_version": schema.Int64Attribute{Optional: true},
					},
				},
			}},
		},
	}}
}

// record keeps the passwords the configuration carries.
func (proofWriteOnlyResource) record(
	ctx context.Context,
	config tfConfigGetter,
	plan tfConfigGetter,
	state stateSetter,
) error {
	var configured, planned proofWriteOnlyModel
	if d := config.Get(ctx, &configured); d.HasError() {
		return diagsError("proof", d)
	}
	if d := plan.Get(ctx, &planned); d.HasError() {
		return diagsError("proof", d)
	}
	proofSeenMu.Lock()
	for name, m := range configured.Machines {
		proofSeenPasswords[name] = m.BMC.PasswordWO.ValueString()
	}
	proofSeenMu.Unlock()
	planned.ID = types.StringValue("proof")
	if d := state.Set(ctx, planned); d.HasError() {
		return diagsError("proof", d)
	}
	return nil
}

func (r proofWriteOnlyResource) Create(
	ctx context.Context,
	req fwresource.CreateRequest,
	resp *fwresource.CreateResponse,
) {
	if err := r.record(ctx, req.Config, req.Plan, &resp.State); err != nil {
		resp.Diagnostics.AddError("proof", err.Error())
	}
}

func (r proofWriteOnlyResource) Update(
	ctx context.Context,
	req fwresource.UpdateRequest,
	resp *fwresource.UpdateResponse,
) {
	if err := r.record(ctx, req.Config, req.Plan, &resp.State); err != nil {
		resp.Diagnostics.AddError("proof", err.Error())
	}
}

func (proofWriteOnlyResource) Read(
	context.Context,
	fwresource.ReadRequest,
	*fwresource.ReadResponse,
) {
}

func (proofWriteOnlyResource) Delete(
	context.Context,
	fwresource.DeleteRequest,
	*fwresource.DeleteResponse,
) {
}

// The framework's Config, Plan and State, as record reads and writes them.
type (
	tfConfigGetter interface {
		Get(ctx context.Context, target any) diag.Diagnostics
	}
	stateSetter interface {
		Set(ctx context.Context, val any) diag.Diagnostics
	}
)
