// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/capi/validators"
)

// The typed stack inputs capi_cluster and capi_node_pool share: a Talos
// Image Factory image, a health check and machine deletion bounds.

// talosImageModel is an Image Factory schematic.
type talosImageModel struct {
	Extensions      types.List   `tfsdk:"extensions"`
	ExtraKernelArgs types.List   `tfsdk:"extra_kernel_args"`
	Bootloader      types.String `tfsdk:"bootloader"`
	Overlay         types.Object `tfsdk:"overlay"` // talosOverlayModel
}

// talosOverlayModel is an Image Factory overlay (a board's firmware).
type talosOverlayModel struct {
	Name  types.String `tfsdk:"name"`
	Image types.String `tfsdk:"image"`
}

// stackHealthCheckModel is a health check, its timeouts Go durations.
type stackHealthCheckModel struct {
	NodeStartupTimeout durationValue `tfsdk:"node_startup_timeout"`
	UnhealthyTimeout   durationValue `tfsdk:"unhealthy_timeout"`
	Remediation        types.Object  `tfsdk:"remediation"` // stackRemediationModel
}

// stackRemediationModel is a health check's remediation.
type stackRemediationModel struct {
	Enabled      types.Bool  `tfsdk:"enabled"`
	MaxUnhealthy types.Int64 `tfsdk:"max_unhealthy"`
	MaxInFlight  types.Int64 `tfsdk:"max_in_flight"`
}

// stackDeletionModel is the machine deletion bounds.
type stackDeletionModel struct {
	DrainTimeout        durationValue `tfsdk:"drain_timeout"`
	VolumeDetachTimeout durationValue `tfsdk:"volume_detach_timeout"`
}

func talosImageAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"extensions":        types.ListType{ElemType: types.StringType},
		"extra_kernel_args": types.ListType{ElemType: types.StringType},
		"bootloader":        types.StringType,
		"overlay":           types.ObjectType{AttrTypes: talosOverlayAttrTypes()},
	}
}

func talosOverlayAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"name": types.StringType, "image": types.StringType}
}

func stackHealthCheckAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"node_startup_timeout": durationType{},
		"unhealthy_timeout":    durationType{},
		"remediation":          types.ObjectType{AttrTypes: stackRemediationAttrTypes()},
	}
}

func stackRemediationAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"enabled":       types.BoolType,
		"max_unhealthy": types.Int64Type,
		"max_in_flight": types.Int64Type,
	}
}

func stackDeletionAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"drain_timeout":         durationType{},
		"volume_detach_timeout": durationType{},
	}
}

func durationAttribute(desc string) schema.StringAttribute {
	return schema.StringAttribute{
		MarkdownDescription: desc,
		Optional:            true,
		CustomType:          durationType{},
		Validators:          []validator.String{validators.DurationValidator()},
	}
}

// talosImageAttribute is an Image Factory schematic.
func talosImageAttribute(desc string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Optional:            true,
		Attributes: map[string]schema.Attribute{
			"extensions": schema.ListAttribute{
				MarkdownDescription: "System extensions (`siderolabs/iscsi-tools`).",
				Optional:            true,
				ElementType:         types.StringType,
			},
			"extra_kernel_args": schema.ListAttribute{
				MarkdownDescription: "Extra kernel arguments.",
				Optional:            true,
				ElementType:         types.StringType,
			},
			"bootloader": schema.StringAttribute{
				MarkdownDescription: "Bootloader (`sd-boot`, `grub`).",
				Optional:            true,
			},
			"overlay": schema.SingleNestedAttribute{
				MarkdownDescription: "Board overlay.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"name":  schema.StringAttribute{Required: true},
					"image": schema.StringAttribute{Required: true},
				},
			},
		},
	}
}

// healthCheckAttribute is a health check; unset values are the stack's
// defaults.
func healthCheckAttribute(desc string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Optional:            true,
		Attributes: map[string]schema.Attribute{
			"node_startup_timeout": durationAttribute(
				"How long a machine may take to join before it is unhealthy (default `30m`).",
			),
			"unhealthy_timeout": durationAttribute(
				"How long a node may be NotReady or Unknown before it is unhealthy (default `30m`).",
			),
			"remediation": schema.SingleNestedAttribute{
				MarkdownDescription: "Whether and how unhealthy machines are replaced.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"enabled": schema.BoolAttribute{
						MarkdownDescription: "Replace unhealthy machines. Off, the check still reports them.",
						Optional:            true,
					},
					"max_unhealthy": schema.Int64Attribute{
						MarkdownDescription: "Replace none while more than this many are unhealthy.",
						Optional:            true,
					},
					"max_in_flight": schema.Int64Attribute{
						MarkdownDescription: "Machines replaced at once.",
						Optional:            true,
					},
				},
			},
		},
	}
}

// deletionAttribute is the machine deletion bounds.
func deletionAttribute(desc string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Optional:            true,
		Attributes: map[string]schema.Attribute{
			"drain_timeout": durationAttribute(
				"How long to drain a node before deleting its machine (default `10m`).",
			),
			"volume_detach_timeout": durationAttribute(
				"How long to wait for volumes to detach (default `5m`).",
			),
		},
	}
}
