// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/capi/validators"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// The bare-metal machines a control plane or a pool owns: a Tinkerbell
// Hardware and, with credentials, a BMC Secret each (capi.MachineObjects).
// Shared by capi_node_pool.machines, capi_cluster.control_plane.machines and
// the bootstrap machine (named).

// stackMachineModel is one machine of a machines map.
type stackMachineModel struct {
	MAC        types.String `tfsdk:"mac"`
	IP         types.String `tfsdk:"ip"`
	IPXEBinary types.String `tfsdk:"ipxe_binary"`
	Disk       types.String `tfsdk:"disk"`
	Arch       types.String `tfsdk:"arch"`
	Variant    types.String `tfsdk:"variant"`
	BMC        types.Object `tfsdk:"bmc"` // stackBMCModel
}

// stackBMCModel is a machine's BMC. password_wo is write-only: it is never
// in a plan or a state, and is sent again when credentials_version changes.
type stackBMCModel struct {
	Host               types.String `tfsdk:"host"`
	Port               types.Int64  `tfsdk:"port"`
	Protocol           types.String `tfsdk:"protocol"`
	InsecureTLS        types.Bool   `tfsdk:"insecure_tls"`
	BootMode           types.String `tfsdk:"boot_mode"`
	Username           types.String `tfsdk:"username"`
	PasswordWO         types.String `tfsdk:"password_wo"`
	CredentialsVersion types.Int64  `tfsdk:"credentials_version"`
}

func stackMachineAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"mac":         types.StringType,
		"ip":          types.StringType,
		"ipxe_binary": types.StringType,
		"disk":        types.StringType,
		"arch":        types.StringType,
		"variant":     types.StringType,
		"bmc":         types.ObjectType{AttrTypes: stackBMCAttrTypes()},
	}
}

func stackBMCAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"host":                types.StringType,
		"port":                types.Int64Type,
		"protocol":            types.StringType,
		"insecure_tls":        types.BoolType,
		"boot_mode":           types.StringType,
		"username":            types.StringType,
		"password_wo":         types.StringType,
		"credentials_version": types.Int64Type,
	}
}

// machineAttributes is a machine's attributes; named adds `name` (the
// bootstrap machine, which is not a map entry).
func machineAttributes(named bool) map[string]schema.Attribute {
	a := map[string]schema.Attribute{
		"mac": schema.StringAttribute{
			MarkdownDescription: "MAC address of the interface the machine boots from: the Hardware's `agentID` and `instance.lookupID`, and the key of its network interface.",
			Required:            true,
			Validators:          []validator.String{validators.MACAddressValidator()},
		},
		"ip": schema.StringAttribute{
			MarkdownDescription: "Pinned IPv4 address, seeded with `network.nodes` when the Hardware is created. Unset, the machine takes one from the address pool.",
			Optional:            true,
			Validators:          []validator.String{validators.IPAddressValidator()},
		},
		"ipxe_binary": schema.StringAttribute{
			MarkdownDescription: "iPXE build smee offers this machine (`snp-x86_64.efi` where iPXE's own driver cannot take the NIC from the firmware).",
			Optional:            true,
		},
		"disk": schema.StringAttribute{
			MarkdownDescription: "Install disk (`/dev/nvme0n1`).",
			Optional:            true,
		},
		"arch": schema.StringAttribute{
			MarkdownDescription: "CPU architecture (`amd64`, `arm64`): the install Task reads it from the Hardware.",
			Optional:            true,
		},
		"variant": schema.StringAttribute{
			MarkdownDescription: "Hardware variant label (`tinkerbell.org/variant`). On a pool machine it defaults to the pool's `variant`.",
			Optional:            true,
		},
		"bmc": bmcAttribute(),
	}
	if named {
		a["name"] = schema.StringAttribute{
			MarkdownDescription: "Machine name: the Hardware's.",
			Required:            true,
		}
	}
	return a
}

// machinesAttribute is a map of machine name to machine. Never Computed: a
// write-only attribute may sit in a map nested attribute only then
// (proofs S3).
func machinesAttribute(desc string) schema.MapNestedAttribute {
	return schema.MapNestedAttribute{
		MarkdownDescription: desc,
		Optional:            true,
		NestedObject: schema.NestedAttributeObject{
			Attributes: machineAttributes(false),
		},
	}
}

// bmcAttribute is a machine's BMC endpoint and credentials.
func bmcAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: "Out-of-band management: the Hardware's `spec.bmc` (Tinkerbell v0.29's v1alpha2), with the credentials in a `<machine>-auth` Secret in its namespace.",
		Optional:            true,
		Attributes: map[string]schema.Attribute{
			"host": schema.StringAttribute{
				MarkdownDescription: "BMC address.",
				Required:            true,
			},
			"port": schema.Int64Attribute{
				MarkdownDescription: "BMC port: the Redfish provider's (`providerOptions.redfish.port`), and Intel AMT's too with `intel_amt`.",
				Optional:            true,
			},
			"protocol": schema.StringAttribute{
				MarkdownDescription: "`redfish` (default: Redfish over gofish with basic auth) or `intel_amt`.",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.OneOf(capi.BMCProtocolRedfish, capi.BMCProtocolIntelAMT),
				},
			},
			"insecure_tls": schema.BoolAttribute{
				MarkdownDescription: "Accept the BMC's certificate without verifying it (`tls.verificationDisabled`). Unset or `false` leaves it to Rufio's `--rufio-verify-bmc-tls`, which does not verify by default.",
				Optional:            true,
			},
			"boot_mode": schema.StringAttribute{
				MarkdownDescription: "Firmware boot mode: `UEFI` or `BIOS` (`Legacy` is BIOS), the Hardware's `platform.firmware`. Unset is UEFI.",
				Optional:            true,
			},
			"username": schema.StringAttribute{
				MarkdownDescription: "BMC user. Without one no Secret is rendered.",
				Optional:            true,
			},
			"password_wo": schema.StringAttribute{
				MarkdownDescription: "BMC password, write-only: never in a plan or a state, sent when the machine is created and again when `credentials_version` changes. Terraform 1.11 or later.",
				Optional:            true,
				Sensitive:           true,
				WriteOnly:           true,
			},
			"credentials_version": schema.Int64Attribute{
				MarkdownDescription: "Change it to send `password_wo` again.",
				Optional:            true,
			},
		},
	}
}
