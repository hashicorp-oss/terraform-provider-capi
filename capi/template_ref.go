// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

// Template references and the template wrapping shared by capi_cluster and
// capi_machine_deployment.

// templateRefValue renders a ref object.
func templateRefValue(gvk k8sschema.GroupVersionKind, namespace, name string) types.Object {
	v, _ := types.ObjectValue(templateRefAttrTypes(), map[string]attr.Value{
		"api_group": types.StringValue(
			gvk.Group,
		),
		"api_version": types.StringValue(gvk.GroupVersion().String()),
		"kind": types.StringValue(
			gvk.Kind,
		),
		"name":      types.StringValue(name),
		"namespace": types.StringValue(namespace),
	})
	return v
}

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

// classRefModel is the ref other resources take.
type classRefModel struct {
	Name      types.String `tfsdk:"name"`
	Namespace types.String `tfsdk:"namespace"`
}

func classRefAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"name": types.StringType, "namespace": types.StringType}
}
