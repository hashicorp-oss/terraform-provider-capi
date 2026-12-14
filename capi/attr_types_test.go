// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/action"
	aschema "github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	eschema "github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// attrTypesRegistry names, by schema path, the hand-written *AttrTypes()
// map that must equal each nested object of every schema the provider
// registers. A path is `<type>.<attribute>...`, where `[]` marks the element
// of a list-nested attribute, `{}` the element of a map-nested one, and `*`
// stands for any one segment. The most specific pattern (the one with the
// fewest `*`) wins. The framework only compares these maps with the schema
// at State.Set, after the object was applied; this test reaches that
// comparison first.
var attrTypesRegistry = map[string]func() map[string]attr.Type{
	// Shared by every type that takes a cluster reference.
	"*.cluster":                       clusterRefAttrTypes,
	"*.cluster.connection":            connectionAttrTypes,
	"*.cluster.connection.kubernetes": kubernetesConfigAttrTypes,
	"*.last_operation":                lastOperationAttrTypes,
	"*.last_operation.waits[]":        operationWaitAttrTypes,
	"*.last_operation.failures[]":     operationFailureAttrTypes,
	"*.last_operation.events[]":       operationEventAttrTypes,
	"*.conditions[]":                  conditionAttrTypes,
	"*.wait":                          objectWaitAttrTypes,

	// capi_cluster
	"capi_cluster.machines[]":                                 clusterMachineAttrTypes,
	"capi_cluster.pools[]":                                    clusterPoolAttrTypes,
	"capi_cluster.stack":                                      stackAttrTypes,
	"capi_cluster.stack.tinkerbell_talos":                     tinkerbellTalosAttrTypes,
	"capi_cluster.stack.tinkerbell_talos.talos":               stackTalosAttrTypes,
	"capi_cluster.stack.tinkerbell_talos.talos.image":         talosImageAttrTypes,
	"capi_cluster.stack.tinkerbell_talos.talos.image.overlay": talosOverlayAttrTypes,
	"capi_cluster.stack.tinkerbell_talos.tinkerbell":          stackTinkerbellAttrTypes,
	"capi_cluster.stack.tinkerbell_talos.tinkerbell.actions":  tinkerbellActionsAttrTypes,
	"capi_cluster.stack.docker_kubeadm":                       emptyAttrTypes,
	"capi_cluster.network":                                    clusterNetworkV7AttrTypes,
	"capi_cluster.network.endpoint":                           endpointAttrTypes,
	"capi_cluster.network.nodes":                              nodeNetworkAttrTypes,
	"capi_cluster.network.nodes.routes[]":                     routeAttrTypes,
	"capi_cluster.addresses":                                  addressesAttrTypes,
	"capi_cluster.addresses.pool":                             addressPoolAttrTypes,
	"capi_cluster.addresses.range":                            addressRangeAttrTypes,
	"capi_cluster.cni":                                        cniAttrTypes,
	"capi_cluster.cni.cilium":                                 ciliumAttrTypes,
	"capi_cluster.control_plane":                              controlPlaneV7AttrTypes,
	"capi_cluster.control_plane.machines{}":                   stackMachineAttrTypes,
	"capi_cluster.control_plane.machines{}.bmc":               stackBMCAttrTypes,
	"capi_cluster.control_plane.rollout":                      controlPlaneRolloutAttrTypes,
	"capi_cluster.control_plane.health_check":                 stackHealthCheckAttrTypes,
	"capi_cluster.control_plane.health_check.remediation":     stackRemediationAttrTypes,
	"capi_cluster.control_plane.deletion":                     stackDeletionAttrTypes,
	"capi_cluster.providers":                                  providersAttrTypes,
	"capi_cluster.providers.*{}":                              providerAttrTypes,
	"capi_cluster.providers.*{}.fetch_config":                 fetchConfigAttrTypes,
	"capi_cluster.providers.*{}.deployment":                   deploymentAttrTypes,
	"capi_cluster.providers.*{}.deployment.containers[]":      containerAttrTypes,
	"capi_cluster.providers.*{}.manager":                      managerAttrTypes,
	"capi_cluster.providers.*{}.patches[]":                    patchAttrTypes,
	"capi_cluster.providers.*{}.patches[].target":             patchSelectorAttrTypes,
	"capi_cluster.management":                                 managementV7AttrTypes,
	"capi_cluster.management.cluster":                         clusterRefAttrTypes,
	"capi_cluster.management.cluster.connection":              connectionAttrTypes,
	"capi_cluster.management.cluster.connection.kubernetes":   kubernetesConfigAttrTypes,
	"capi_cluster.bootstrap":                                  bootstrapV7AttrTypes,
	"capi_cluster.bootstrap.coreos":                           bootstrapCoreOSAttrTypes,
	"capi_cluster.bootstrap.coreos.machine":                   namedStackMachineAttrTypes,
	"capi_cluster.bootstrap.coreos.machine.bmc":               stackBMCAttrTypes,
	"capi_cluster.bootstrap.coreos.boot":                      bootAttrTypes,
	"capi_cluster.bootstrap.coreos.iso":                       coreosISOAttrTypes,
	"capi_cluster.bootstrap.coreos.k3s":                       coreosK3sAttrTypes,
	"capi_cluster.bootstrap.coreos.serve":                     coreosServeAttrTypes,
	"capi_cluster.bootstrap.coreos.workloads[]":               workloadSelectorAttrTypes,
	"capi_cluster.manifests":                                  manifestsAttrTypes,
	"capi_cluster.ref":                                        clusterRefAttrTypes,
	"capi_cluster.ref.connection":                             connectionAttrTypes,
	"capi_cluster.ref.connection.kubernetes":                  kubernetesConfigAttrTypes,

	// capi_machine_deployment
	"capi_machine_deployment.infrastructure": nodeGroupSpecAttrTypes,
	"capi_machine_deployment.bootstrap":      nodeGroupSpecAttrTypes,
	"capi_machine_deployment.class":          nodeGroupClassAttrTypes,
	"capi_machine_deployment.autoscaling":    autoscalingAttrTypes,
	"capi_machine_deployment.rollout":        rolloutAttrTypes,
	"capi_machine_deployment.deletion":       nodeDeletionAttrTypes,
	"capi_machine_deployment.status":         nodeGroupStatusAttrTypes,

	// capi_node_pool
	"capi_node_pool.machines{}":               stackMachineAttrTypes,
	"capi_node_pool.machines{}.bmc":           stackBMCAttrTypes,
	"capi_node_pool.talos":                    poolTalosAttrTypes,
	"capi_node_pool.talos.image":              talosImageAttrTypes,
	"capi_node_pool.talos.image.overlay":      talosOverlayAttrTypes,
	"capi_node_pool.autoscaling":              autoscalingAttrTypes,
	"capi_node_pool.rollout":                  rolloutAttrTypes,
	"capi_node_pool.health_check":             stackHealthCheckAttrTypes,
	"capi_node_pool.health_check.remediation": stackRemediationAttrTypes,
	"capi_node_pool.deletion":                 stackDeletionAttrTypes,

	// capi_machine_health_check
	"capi_machine_health_check.unhealthy_node_conditions[]":    unhealthyConditionAttrTypes,
	"capi_machine_health_check.unhealthy_machine_conditions[]": unhealthyConditionAttrTypes,
	"capi_machine_health_check.remediation":                    remediationAttrTypes,
	"capi_machine_health_check.remediation.template":           remediationTemplateAttrTypes,
	"capi_machine_health_check.status":                         healthCheckStatusAttrTypes,

	// capi_helm_chart_proxy
	"capi_helm_chart_proxy.chart":             helmChartAttrTypes,
	"capi_helm_chart_proxy.release":           helmChartReleaseAttrTypes,
	"capi_helm_chart_proxy.options":           helmOptionsAttrTypes,
	"capi_helm_chart_proxy.options.install":   helmInstallOptionsAttrTypes,
	"capi_helm_chart_proxy.options.upgrade":   helmUpgradeOptionsAttrTypes,
	"capi_helm_chart_proxy.options.uninstall": helmUninstallOptionsAttrTypes,
	"capi_helm_chart_proxy.credentials":       helmCredentialsAttrTypes,
	"capi_helm_chart_proxy.tls":               helmTLSAttrTypes,
	"capi_helm_chart_proxy.status":            helmChartProxyStatusAttrTypes,
	"capi_helm_chart_proxy.status.releases[]": helmReleaseStatusAttrTypes,

	// capi_cluster_resource_set
	"capi_cluster_resource_set.wait":                          resourceSetWaitAttrTypes,
	"capi_cluster_resource_set.objects[]":                     appliedObjectAttrTypes,
	"capi_cluster_resource_set.status":                        resourceSetStatusAttrTypes,
	"capi_cluster_resource_set.status.clusters[]":             resourceSetClusterStatusAttrTypes,
	"capi_cluster_resource_set.status.clusters[].resources[]": resourceBindingAttrTypes,

	// capi_hardware
	"capi_hardware.network": networkAttrTypes,
	"capi_hardware.disk":    diskAttrTypes,
	"capi_hardware.bmc":     bmcAttrTypes,
	"capi_hardware.status":  hardwareStatusAttrTypes,

	// capi_object
	"capi_object.seed": objectSeedAttrTypes,

	// data sources
	"capi_provider_components.fetch_config": fetchConfigAttrTypes,
	"capi_provider_components.kinds{}":      kindRefAttrTypes,
}

// attrTypesSkipped are the nested objects no map in this package renders:
// the timeouts block belongs to terraform-plugin-framework-timeouts.
var attrTypesSkipped = map[string]bool{"timeouts": true}

// nestedObjectTypes collects, by path, the object type of every nested
// attribute of a schema, recursing into nested objects.
func nestedObjectTypes(
	prefix string,
	attrs map[string]any,
	out map[string]attr.Type,
) {
	for name, a := range attrs {
		if attrTypesSkipped[name] {
			continue
		}
		p := prefix + "." + name
		switch v := a.(type) {
		case schema.SingleNestedAttribute:
			out[p] = v.GetType()
			nestedObjectTypes(p, resourceAttrs(v.Attributes), out)
		case schema.ListNestedAttribute:
			out[p+"[]"] = v.NestedObject.Type()
			nestedObjectTypes(p+"[]", resourceAttrs(v.NestedObject.Attributes), out)
		case schema.SetNestedAttribute:
			out[p+"[]"] = v.NestedObject.Type()
			nestedObjectTypes(p+"[]", resourceAttrs(v.NestedObject.Attributes), out)
		case schema.MapNestedAttribute:
			out[p+"{}"] = v.NestedObject.Type()
			nestedObjectTypes(p+"{}", resourceAttrs(v.NestedObject.Attributes), out)
		case dschema.SingleNestedAttribute:
			out[p] = v.GetType()
			nestedObjectTypes(p, dataSourceAttrs(v.Attributes), out)
		case dschema.ListNestedAttribute:
			out[p+"[]"] = v.NestedObject.Type()
			nestedObjectTypes(p+"[]", dataSourceAttrs(v.NestedObject.Attributes), out)
		case dschema.MapNestedAttribute:
			out[p+"{}"] = v.NestedObject.Type()
			nestedObjectTypes(p+"{}", dataSourceAttrs(v.NestedObject.Attributes), out)
		case eschema.SingleNestedAttribute:
			out[p] = v.GetType()
			nestedObjectTypes(p, ephemeralAttrs(v.Attributes), out)
		case eschema.ListNestedAttribute:
			out[p+"[]"] = v.NestedObject.Type()
			nestedObjectTypes(p+"[]", ephemeralAttrs(v.NestedObject.Attributes), out)
		case eschema.MapNestedAttribute:
			out[p+"{}"] = v.NestedObject.Type()
			nestedObjectTypes(p+"{}", ephemeralAttrs(v.NestedObject.Attributes), out)
		case aschema.SingleNestedAttribute:
			out[p] = v.GetType()
			nestedObjectTypes(p, actionAttrs(v.Attributes), out)
		case aschema.ListNestedAttribute:
			out[p+"[]"] = v.NestedObject.Type()
			nestedObjectTypes(p+"[]", actionAttrs(v.NestedObject.Attributes), out)
		case aschema.MapNestedAttribute:
			out[p+"{}"] = v.NestedObject.Type()
			nestedObjectTypes(p+"{}", actionAttrs(v.NestedObject.Attributes), out)
		}
	}
}

func resourceAttrs(m map[string]schema.Attribute) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func dataSourceAttrs(m map[string]dschema.Attribute) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func ephemeralAttrs(m map[string]eschema.Attribute) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func actionAttrs(m map[string]aschema.Attribute) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// providerSchemaObjects collects the nested object types of every schema
// the provider registers, keyed by `<type>.<path>`.
func providerSchemaObjects(t *testing.T) map[string]attr.Type {
	t.Helper()
	ctx := context.Background()
	p, ok := New("test")().(*capiProvider)
	if !ok {
		t.Fatalf("New() returned %T, want *capiProvider", New("test")())
	}
	out := map[string]attr.Type{}
	for _, newRes := range p.Resources(ctx) {
		r := newRes()
		var md resource.MetadataResponse
		r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "capi"}, &md)
		var s resource.SchemaResponse
		r.Schema(ctx, resource.SchemaRequest{}, &s)
		if s.Diagnostics.HasError() {
			t.Fatalf("%s schema: %v", md.TypeName, s.Diagnostics)
		}
		nestedObjectTypes(md.TypeName, resourceAttrs(s.Schema.Attributes), out)
	}
	for _, newDS := range p.DataSources(ctx) {
		d := newDS()
		var md datasource.MetadataResponse
		d.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "capi"}, &md)
		var s datasource.SchemaResponse
		d.Schema(ctx, datasource.SchemaRequest{}, &s)
		if s.Diagnostics.HasError() {
			t.Fatalf("%s schema: %v", md.TypeName, s.Diagnostics)
		}
		nestedObjectTypes(md.TypeName, dataSourceAttrs(s.Schema.Attributes), out)
	}
	for _, newEph := range p.EphemeralResources(ctx) {
		e := newEph()
		var md ephemeral.MetadataResponse
		e.Metadata(ctx, ephemeral.MetadataRequest{ProviderTypeName: "capi"}, &md)
		var s ephemeral.SchemaResponse
		e.Schema(ctx, ephemeral.SchemaRequest{}, &s)
		if s.Diagnostics.HasError() {
			t.Fatalf("%s schema: %v", md.TypeName, s.Diagnostics)
		}
		nestedObjectTypes(md.TypeName, ephemeralAttrs(s.Schema.Attributes), out)
	}
	for _, newAct := range p.Actions(ctx) {
		a := newAct()
		var md action.MetadataResponse
		a.Metadata(ctx, action.MetadataRequest{ProviderTypeName: "capi"}, &md)
		var s action.SchemaResponse
		a.Schema(ctx, action.SchemaRequest{}, &s)
		if s.Diagnostics.HasError() {
			t.Fatalf("%s schema: %v", md.TypeName, s.Diagnostics)
		}
		nestedObjectTypes(md.TypeName, actionAttrs(s.Schema.Attributes), out)
	}
	return out
}

// matchAttrTypesPattern reports whether a registry pattern names a path:
// segment by segment, `*` standing for any one segment.
func matchAttrTypesPattern(pattern, path string) bool {
	ps, ss := strings.Split(pattern, "."), strings.Split(path, ".")
	if len(ps) != len(ss) {
		return false
	}
	for i := range ps {
		if ps[i] == ss[i] {
			continue
		}
		// `*`, `*[]` and `*{}` match any one name of the same collection kind.
		if !strings.HasPrefix(ps[i], "*") || collectionKind(ps[i]) != collectionKind(ss[i]) {
			return false
		}
	}
	return true
}

// collectionKind is a path segment's `[]` or `{}` suffix, "" for a single
// nested object.
func collectionKind(segment string) string {
	for _, k := range []string{"[]", "{}"} {
		if strings.HasSuffix(segment, k) {
			return k
		}
	}
	return ""
}

// attrTypesFor finds the most specific registry entry for a path.
func attrTypesFor(path string) (string, func() map[string]attr.Type, bool) {
	best, bestWild := "", -1
	for pattern := range attrTypesRegistry {
		if !matchAttrTypesPattern(pattern, path) {
			continue
		}
		wild := strings.Count(pattern, "*")
		if bestWild < 0 || wild < bestWild {
			best, bestWild = pattern, wild
		}
	}
	if bestWild < 0 {
		return "", nil, false
	}
	return best, attrTypesRegistry[best], true
}

// TestAttrTypes_MatchSchemas ties every hand-written *AttrTypes() map to
// the nested object it renders: a schema attribute added without its map
// entry (or the reverse) fails here instead of at apply, after the object
// was written, with the framework's "Value Conversion Error".
func TestAttrTypes_MatchSchemas(t *testing.T) {
	objects := providerSchemaObjects(t)
	if len(objects) == 0 {
		t.Fatal("no nested objects found in any schema")
	}
	paths := make([]string, 0, len(objects))
	for p := range objects {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	used := map[string]bool{}
	for _, p := range paths {
		pattern, fn, ok := attrTypesFor(p)
		if !ok {
			t.Errorf("%s: no *AttrTypes() registered in attrTypesRegistry", p)
			continue
		}
		used[pattern] = true
		want, got := objects[p], types.ObjectType{AttrTypes: fn()}
		if !got.Equal(want) {
			t.Errorf(
				"%s (%s): the map differs from the schema\n  map:    %s\n  schema: %s",
				p,
				pattern,
				got.String(),
				want.String(),
			)
		}
	}
	for pattern := range attrTypesRegistry {
		if !used[pattern] {
			t.Errorf("%s: registered but no schema has such a nested object", pattern)
		}
	}
}

// emptyAttrTypes is the attribute map of an object with no attributes.
func emptyAttrTypes() map[string]attr.Type { return map[string]attr.Type{} }
