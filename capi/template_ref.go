// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Template references and the template wrapping shared by capi_cluster and
// capi_machine_deployment.

func templateRefAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"api_group": types.StringType, "api_version": types.StringType, "kind": types.StringType,
		"name": types.StringType, "namespace": types.StringType,
	}
}

func templateRefOptional(desc string) schema.SingleNestedAttribute {
	a := templateRefSchema(desc)
	a.Required, a.Optional = false, true
	return a
}
