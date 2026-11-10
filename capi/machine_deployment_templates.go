// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

// Roles of a direct-mode node group's own templates.
const (
	nodeGroupRoleMachine   = "machine"
	nodeGroupRoleBootstrap = "bootstrap"
)

// nodeGroupTemplates renders a direct-mode group's own templates: the
// infrastructure provider's MachineTemplate from InfrastructureSpec and the
// bootstrap provider's ConfigTemplate from its defaults and BootstrapSpec,
// named <cluster>-<group>-<hash> unless recorded keeps a name, and points
// in's refs at them.
func nodeGroupTemplates(
	catalog *capi.KindCatalog,
	in *nodeGroupInputs,
	recorded map[string]capi.RecordedTemplate,
) (infra, boot unstructured.Unstructured, used map[string]capi.RecordedTemplate, err error) {
	infraKey := capi.ProviderKey{
		Type: capi.ProviderTypeInfrastructure,
		Name: in.InfrastructureProvider,
	}
	bootKey := capi.ProviderKey{Type: capi.ProviderTypeBootstrap, Name: in.BootstrapProvider}
	infraGVK, err := nodeGroupTemplateKind(
		catalog,
		infraKey,
		"MachineTemplate",
		"infrastructure.kind",
		in.InfrastructureKind,
		recorded[nodeGroupRoleMachine],
	)
	if err != nil {
		return infra, boot, nil, err
	}
	bootGVK, err := nodeGroupTemplateKind(
		catalog,
		bootKey,
		"ConfigTemplate",
		"bootstrap.kind",
		in.BootstrapKind,
		recorded[nodeGroupRoleBootstrap],
	)
	if err != nil {
		return infra, boot, nil, err
	}
	base := in.Cluster + "-" + in.Name
	infra, infraRec, err := capi.TemplateObject(
		infraGVK,
		in.Namespace,
		base,
		in.Cluster,
		in.InfrastructureSpec,
		recorded[nodeGroupRoleMachine],
	)
	if err != nil {
		return infra, boot, nil, err
	}
	boot, bootRec, err := capi.TemplateObject(
		bootGVK, in.Namespace, base, in.Cluster,
		capi.BuildSpec(capi.ProviderDefaults(bootKey), in.BootstrapSpec),
		recorded[nodeGroupRoleBootstrap])
	if err != nil {
		return infra, boot, nil, err
	}
	refTo := func(o unstructured.Unstructured) *objectRef {
		gvk := o.GroupVersionKind()
		return &objectRef{
			APIGroup:   gvk.Group,
			APIVersion: o.GetAPIVersion(),
			Kind:       o.GetKind(),
			Name:       o.GetName(),
			Namespace:  in.Namespace,
		}
	}
	in.Infrastructure, in.Bootstrap = refTo(infra), refTo(boot)
	return infra, boot, map[string]capi.RecordedTemplate{
		nodeGroupRoleMachine:   infraRec,
		nodeGroupRoleBootstrap: bootRec,
	}, nil
}

// nodeGroupTemplateKind resolves a template's kind: the explicit one, or
// the catalog's heuristic, which must still answer what the recorded
// template was rendered under (else the attribute to set is named, rather
// than the group rolling onto another kind unasked).
func nodeGroupTemplateKind(
	catalog *capi.KindCatalog,
	key capi.ProviderKey,
	suffix, attribute, explicit string,
	recorded capi.RecordedTemplate,
) (k8sschema.GroupVersionKind, error) {
	gvk, err := catalog.ResolveAs(key, suffix, explicit)
	if err != nil {
		return gvk, err
	}
	if explicit == "" && recorded.Kind != "" && recorded.Kind != gvk.Kind {
		return gvk, fmt.Errorf(
			"kind *%s of provider %s now resolves to %s, but the group's template %s is a %s: set %s = %q to keep it, or %q to roll the group onto %s",
			suffix,
			key.Name,
			gvk.Kind,
			recorded.Name,
			recorded.Kind,
			attribute,
			recorded.Kind,
			gvk.Kind,
			gvk.Kind,
		)
	}
	return gvk, nil
}

// upgradeNodeGroupV1JSON rewrites a version-1 node group (template refs)
// into version 2 (its own infrastructure and bootstrap specs). Refs to
// templates other resources owned cannot become specs without reading the
// cluster, so such a state is refused with the way forward.
func upgradeNodeGroupV1JSON(raw []byte) ([]byte, error) {
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("decoding state: %w", err)
	}
	if t, ok := state["template"]; ok && len(t) > 0 && string(t) != "null" {
		var name string
		_ = json.Unmarshal(state["name"], &name)
		return nil, fmt.Errorf(
			"capi_machine_deployment %s references templates (template = {...}); schema 2 renders the group's own from infrastructure and bootstrap specs. "+
				"Remove it from state and import it: terraform state rm <address> && terraform import <address> <namespace>/<cluster>/%s@<context>",
			name,
			name,
		)
	}
	delete(state, "template")
	state["infrastructure"] = nullJSON
	state["bootstrap"] = nullJSON
	return json.Marshal(state)
}

// nodeGroupUpgraders take a node group from version 0 (cluster name) and 1
// (template refs) to version 2.
func nodeGroupUpgraders() map[int64]resource.StateUpgrader {
	return map[int64]resource.StateUpgrader{
		0: rawJSONUpgrader(0, func(raw []byte) ([]byte, error) {
			v1, err := upgradeClusterNameToRefJSON(raw)
			if err != nil {
				return nil, err
			}
			return upgradeNodeGroupV1JSON(v1)
		}),
		1: rawJSONUpgrader(1, upgradeNodeGroupV1JSON),
	}
}

// liveTemplate reads the template an object references at path: its
// spec.template.spec, its name with the hash the generator would give that
// spec, and the provider that serves its kind.
func liveTemplate(
	ctx context.Context,
	client *capi.ObjectClient,
	catalog *capi.KindCatalog,
	obj *unstructured.Unstructured,
	namespace string,
	path ...string,
) (map[string]any, capi.RecordedTemplate, capi.ProviderKey, error) {
	ref, found, _ := unstructured.NestedMap(obj.Object, path...)
	if !found {
		return nil, capi.RecordedTemplate{}, capi.ProviderKey{}, fmt.Errorf(
			"%s has no %v",
			obj.GetName(),
			path,
		)
	}
	kind, _ := ref["kind"].(string)
	name, _ := ref["name"].(string)
	group, _ := ref["apiGroup"].(string)
	if apiVersion, _ := ref["apiVersion"].(string); group == "" {
		group = gvkFor(apiVersion, "").Group
	}
	provider, gvk, err := catalog.ProviderOf(k8sschema.GroupKind{Group: group, Kind: kind})
	if err != nil {
		return nil, capi.RecordedTemplate{}, capi.ProviderKey{}, err
	}
	tmpl, err := client.Get(ctx, gvk, namespace, name)
	if err != nil {
		return nil, capi.RecordedTemplate{}, provider, err
	}
	spec, _, _ := unstructured.NestedMap(tmpl.Object, "spec", "template", "spec")
	if spec == nil {
		spec = map[string]any{}
	}
	hash, err := capi.SpecHash(map[string]any{"template": map[string]any{"spec": spec}})
	if err != nil {
		return nil, capi.RecordedTemplate{}, provider, err
	}
	return spec, capi.RecordedTemplate{
		Name:       name,
		Hash:       hash,
		APIVersion: gvk.GroupVersion().String(),
		Kind:       gvk.Kind,
	}, provider, nil
}
