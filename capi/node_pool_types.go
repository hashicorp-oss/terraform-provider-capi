// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// poolTalosModel is a pool's Talos overrides on its topology entry: the
// class variables imageFactory and workerStrategicPatches.
type poolTalosModel struct {
	Image         types.Object `tfsdk:"image"` // talosImageModel
	ConfigPatches types.List   `tfsdk:"config_patches"`
}

func poolTalosAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"image":          types.ObjectType{AttrTypes: talosImageAttrTypes()},
		"config_patches": types.ListType{ElemType: types.StringType},
	}
}
