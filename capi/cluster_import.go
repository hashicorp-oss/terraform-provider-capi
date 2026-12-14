// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// Importing a cluster (docs/superpowers/specs/2026-11-06-cluster-import-design.md):
// the import reads the live cluster into the state Create would have stored
// for its canonical configuration, and the first update afterwards checks
// that it would not re-point the Cluster at other objects.

// privateKeyImport marks a state written by an import until the first
// update has checked it against the live cluster.
const privateKeyImport = "import"

// importMarkerVersion is the version of importMarker.
const importMarkerVersion = 1

// importMarker is the value of privateKeyImport.
type importMarker struct {
	Version int `json:"v"`
}

// importedCluster reads what an import puts in state: the live cluster's
// inputs, and whether it manages itself. A variable so tests import without
// a cluster.
var importedCluster = func(
	ctx context.Context,
	conn connectionModel,
	namespace, name string,
) (*capi.ClusterInputs, bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	opened, cleanup, err := conn.open(ctx, name, time.Hour)
	defer cleanup()
	if err != nil {
		diags.AddError("Management cluster connection", err.Error())
		return nil, false, diags
	}
	client, err := capi.NewObjectClient(opened.Cluster, capi.DefaultFieldManager)
	if err != nil {
		diags.AddError("Management cluster connection", err.Error())
		return nil, false, diags
	}
	live, err := capi.ReadLiveCluster(ctx, client, namespace, name)
	if errors.Is(err, capi.ErrClusterNotFound) {
		diags.AddError(
			"Cluster not found",
			fmt.Sprintf(
				"There is no Cluster %s/%s on the management cluster the import ID names.",
				namespace,
				name,
			),
		)
		return nil, false, diags
	}
	if err != nil {
		diags.AddError("Reading the cluster", err.Error())
		return nil, false, diags
	}
	in, err := live.Inputs()
	if err != nil {
		diags.AddError("Reading the cluster", err.Error())
		return nil, false, diags
	}
	self, err := capi.ManagesItself(ctx, client, namespace, name)
	if err != nil {
		tflog.Debug(ctx, "Could not tell whether the cluster manages itself", map[string]any{
			"error": err.Error(),
		})
	}
	return in, self, diags
}

// liveClusterFor reads the live cluster the first update after an import
// checks against. A variable so tests run without a cluster.
var liveClusterFor = func(
	ctx context.Context,
	kubeconfig, namespace, name string,
) (*capi.LiveCluster, error) {
	client, err := capi.NewObjectClient(
		&capi.Cluster{Name: "management", KubeconfigPath: kubeconfig},
		capi.DefaultFieldManager,
	)
	if err != nil {
		return nil, err
	}
	return capi.ReadLiveCluster(ctx, client, namespace, name)
}

// ImportState imports a cluster by `[namespace/]name[@<context>]` from the
// management cluster the kubeconfig context names (KUBE_CONFIG_PATH, else
// ~/.kube/config), reading the inputs the live cluster states. A cluster
// that cannot be read is an import error.
func (r *clusterResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	importedID, d := importID(ctx, req, namespacedImportID)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	rest, conn, err := splitImportConnection(importedID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	id := strings.TrimSpace(rest)
	namespace, name := "default", id
	if i := strings.LastIndex(id, "/"); i >= 0 {
		namespace, name = strings.TrimSpace(id[:i]), strings.TrimSpace(id[i+1:])
	}
	if name == "" || strings.Contains(id, ":") {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("Expected [namespace/]name[@<context>], got %q.", importedID),
		)
		return
	}
	if namespace == "" {
		namespace = "default"
	}

	in, self, d := importedCluster(ctx, conn, namespace, name)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	data, d := importedModel(ctx, namespace, name, in)
	resp.Diagnostics.Append(d...)
	if len(in.Recorded) > 0 || len(in.Kinds) > 0 {
		// The class's templates keep their live names until their specs
		// change, and the objects their kinds until the configuration names
		// another.
		resp.Diagnostics.Append(saveTemplateRecord(
			ctx,
			resp.Private,
			&templateRecord{Current: in.Recorded, Kinds: in.Kinds},
		)...)
	}
	mgmt := nullManagement()
	mgmt.Kubernetes = conn.Kubernetes
	data.Management, d = types.ObjectValueFrom(ctx, managementAttrTypes(), mgmt)
	resp.Diagnostics.Append(d...)
	resp.Diagnostics.Append(setRef(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Schema 7 imports a cluster as self-hosted (design §5.4).
	imported := nullClusterModel()
	imported.Name, imported.Namespace = data.Name, data.Namespace
	resp.Diagnostics.Append(setV7(ctx, &resp.State, &imported, &data)...)
	resp.Diagnostics.Append(markImported(ctx, resp.Private)...)
	resp.Diagnostics.Append(saveManagesItself(ctx, resp.Private, self)...)
	if self {
		resp.Diagnostics.AddWarning(
			"Cluster manages itself",
			fmt.Sprintf(
				"Cluster %s/%s holds its own Cluster object: the import's kubeconfig context and the Cluster's kubeconfig Secret reach the same cluster. "+
					"It is imported as externally managed, since importing a self-managed cluster is not supported yet; "+
					"its root credential is captured into provider_secrets, so later runs and the resources built from its ref "+
					"reach it without this kubeconfig. "+
					"Destroying it through this resource would delete the Cluster object on the cluster itself, "+
					"which tears down the nodes running its controllers, so a plan that destroys or replaces it is refused "+
					"unless deletion_protection is false. A removed block with destroy = false (or terraform state rm) stops managing it.",
				namespace,
				name,
			),
		)
	}
	resp.Diagnostics.Append(
		setIdentity(
			ctx,
			resp.Identity,
			namespacedIdentity(types.StringValue(namespace), types.StringValue(name)),
		)...)
}

// importedModel is the state an import writes: what Create would have
// stored for the cluster's canonical configuration. What the cluster cannot
// state (specs, manifests, inventory, management, timeouts) is null; wait
// is its default; status is completed by the Read that follows.
func importedModel(
	ctx context.Context,
	namespace, name string,
	in *capi.ClusterInputs,
) (clusterV6Model, diag.Diagnostics) {
	var diags diag.Diagnostics
	data := clusterV6Model{
		Name:              types.StringValue(name),
		Namespace:         types.StringValue(namespace),
		Id:                types.StringValue(name),
		KubernetesVersion: stringOrNull(in.KubernetesVersion),
		ProviderSecrets:   types.DynamicNull(),
		Infrastructure:    types.ObjectNull(infrastructureSpecAttrTypes()),
		ControlPlane:      types.ObjectNull(controlPlaneSpecAttrTypes()),
		Class:             types.ObjectNull(classAttrTypes()),
		Variables:         types.DynamicNull(),
		Management:        types.ObjectNull(managementAttrTypes()),
		Ref:               types.ObjectNull(clusterRefAttrTypes()),
		Manifests:         types.ObjectNull(manifestsAttrTypes()),
		Inventory:         types.ObjectNull(inventoryAttrTypes()),
		LastOperation:     lastOperationNull(),
		Timeouts:          timeoutsNullValue(),
	}

	var d diag.Diagnostics
	data.Network, d = networkFromLive(ctx, in.Network)
	diags.Append(d...)

	switch {
	case in.ClassSpec != nil:
		data.Class, d = importedClass(ctx, in.ClassSpec)
		diags.Append(d...)
		data.Variables, d = dynamicFromGo(mapOrNil(in.TopologyVariables))
		diags.Append(d...)
	case in.Class != nil:
		// A class that was not read: its name only.
		data.Class, d = types.ObjectValueFrom(ctx, classAttrTypes(), classModel{
			Name:         stringOrNull(in.Class.Name),
			Variables:    types.DynamicNull(),
			Patches:      types.DynamicNull(),
			Workers:      types.DynamicNull(),
			Bootstrap:    types.ObjectNull(classBootstrapAttrTypes()),
			ControlPlane: types.ObjectNull(classControlPlaneAttrTypes()),
		})
		diags.Append(d...)
	}
	if in.Infrastructure != "" {
		infraSpec, d := dynamicFromGo(mapOrNil(in.InfrastructureSpec))
		diags.Append(d...)
		data.Infrastructure, d = types.ObjectValueFrom(
			ctx,
			infrastructureSpecAttrTypes(),
			infrastructureSpecModel{
				Provider: types.StringValue(in.Infrastructure),
				Spec:     infraSpec,
			},
		)
		diags.Append(d...)
	}

	cp := controlPlaneSpecModel{
		Provider:       stringOrNull(in.ControlPlane),
		Replicas:       types.Int64Null(),
		Infrastructure: types.ObjectNull(templateRefAttrTypes()),
		MachineSpec:    types.DynamicNull(),
		Spec:           types.DynamicNull(),
	}
	if in.ControlPlaneReplicas != nil {
		cp.Replicas = types.Int64Value(*in.ControlPlaneReplicas)
	}
	if in.Template != nil {
		cp.Infrastructure = templateRefValue(in.Template.GVK, namespace, in.Template.Name)
	}
	if in.MachineSpec != nil {
		cp.MachineSpec, d = dynamicFromMap(in.MachineSpec)
		diags.Append(d...)
	}
	if len(in.ControlPlaneSpec) > 0 {
		cp.Spec, d = dynamicFromMap(in.ControlPlaneSpec)
		diags.Append(d...)
	}
	if !cp.Provider.IsNull() || !cp.Replicas.IsNull() || !cp.Infrastructure.IsNull() ||
		!cp.MachineSpec.IsNull() {
		data.ControlPlane, d = types.ObjectValueFrom(ctx, controlPlaneSpecAttrTypes(), cp)
		diags.Append(d...)
	}

	data.Wait, d = types.ObjectValueFrom(ctx, waitAttrTypes(), waitModel{
		Conditions: types.ListValueMust(
			types.StringType,
			[]attr.Value{types.StringValue(defaultWaitCondition)},
		),
	})
	diags.Append(d...)
	data.Status = types.ObjectValueMust(statusAttrTypes(), map[string]attr.Value{
		"phase":             types.StringValue(string(capi.PhaseReady)),
		"error":             types.StringNull(),
		"endpoint":          types.StringNull(),
		"ca_certificate":    types.StringNull(),
		"description":       types.StringNull(),
		"bootstrap_cluster": types.StringNull(),
		"conditions":        types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
	})
	return data, diags
}

// networkFromLive is the network attribute for a live cluster's network, null
// when the cluster sets none of it.
func networkFromLive(ctx context.Context, net capi.NetworkConfig) (types.Object, diag.Diagnostics) {
	var diags diag.Diagnostics
	if net.ControlPlaneEndpoint == nil && len(net.PodCIDRs) == 0 && len(net.ServiceCIDRs) == 0 &&
		net.ServiceDomain == "" {
		return types.ObjectNull(clusterNetworkAttrTypes()), diags
	}
	m := clusterNetworkModel{
		ControlPlaneEndpoint: types.ObjectNull(endpointAttrTypes()),
		Pods:                 types.ObjectNull(networkRangesAttrTypes()),
		Services:             types.ObjectNull(networkRangesAttrTypes()),
		ServiceDomain:        stringOrNull(net.ServiceDomain),
	}
	var d diag.Diagnostics
	if ep := net.ControlPlaneEndpoint; ep != nil {
		port := types.Int64Null()
		if ep.Port != 0 {
			port = types.Int64Value(int64(ep.Port))
		}
		m.ControlPlaneEndpoint, d = types.ObjectValueFrom(ctx, endpointAttrTypes(), endpointModel{
			Host: types.StringValue(ep.Host),
			Port: port,
		})
		diags.Append(d...)
	}
	ranges := func(cidrs []string) types.Object {
		if len(cidrs) == 0 {
			return types.ObjectNull(networkRangesAttrTypes())
		}
		list, d := types.ListValueFrom(ctx, types.StringType, cidrs)
		diags.Append(d...)
		obj, d := types.ObjectValueFrom(
			ctx,
			networkRangesAttrTypes(),
			networkRangesModel{CIDRBlocks: list},
		)
		diags.Append(d...)
		return obj
	}
	m.Pods = ranges(net.PodCIDRs)
	m.Services = ranges(net.ServiceCIDRs)
	obj, d := types.ObjectValueFrom(ctx, clusterNetworkAttrTypes(), m)
	diags.Append(d...)
	return obj, diags
}

// importPending reports whether the state was written by an import that no
// update has checked yet.
func importPending(ctx context.Context, r privateReader) (bool, diag.Diagnostics) {
	if r == nil {
		return false, nil
	}
	raw, diags := r.GetKey(ctx, privateKeyImport)
	if diags.HasError() || len(raw) == 0 {
		return false, diags
	}
	var m importMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		// Anything recorded marks a pending import.
		return true, diags
	}
	diags.Append(checkPrivateVersion("import marker", m.Version, importMarkerVersion)...)
	return true, diags
}

// clearImportMarker drops the import marker after a successful update.
func clearImportMarker(ctx context.Context, w privateWriter) diag.Diagnostics {
	return w.SetKey(ctx, privateKeyImport, nil)
}

// adoptImported is the first update after an import, before anything else
// is applied: render what the update would apply and refuse when it would
// re-point the live Cluster at other objects; then re-apply the cluster as
// the import read it (state) and take its fields over from the managers
// that applied it before, so what the update drops is removed.
func (r *clusterResource) adoptImported(
	ctx context.Context,
	plan, state *clusterV6Model,
	cp *capi.Checkpoint,
	recorded map[string]capi.RecordedTemplate,
	takeOver *capi.TakeOverReport,
) diag.Diagnostics {
	var diags diag.Diagnostics
	kubeconfig, cleanup, err := r.managementKubeconfig(ctx, state, cp)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		diags.AddError("Management cluster connection", err.Error())
		return diags
	}
	opts, d := buildCreateOptions(ctx, plan)
	diags.Append(d...)
	if opts != nil {
		opts.Recorded = recorded
	}
	if diags.HasError() {
		return diags
	}
	opts.ManagementKubeconfig = kubeconfig
	rendered, err := r.manager.RenderCluster(ctx, *opts)
	if err != nil {
		diags.AddError("Rendering the cluster", err.Error())
		return diags
	}
	live, err := liveClusterFor(
		ctx,
		kubeconfig,
		state.Namespace.ValueString(),
		state.Name.ValueString(),
	)
	if err != nil {
		diags.AddError("Reading the imported cluster", err.Error())
		return diags
	}
	if err := capi.CheckAdoption(rendered, live); err != nil {
		diags.AddError(
			"Imported cluster does not match the configuration",
			err.Error()+"\n\nName the live objects in the configuration "+
				"(control_plane.infrastructure for the control plane's machine template, class for a topology cluster), "+
				"or stop managing the cluster with `terraform state rm`.",
		)
		return diags
	}
	imported, d := buildCreateOptions(ctx, state)
	diags.Append(d...)
	if diags.HasError() {
		return diags
	}
	imported.Recorded = recorded
	imported.ManagementKubeconfig = kubeconfig
	imported.TakeOver = takeOver
	if err := r.manager.AdoptCluster(ctx, *imported); err != nil {
		diags.AddError("Taking over the imported cluster", err.Error())
	}
	return diags
}

// stringRequiresReplaceIfRecorded requires replacement when a value the
// state records changes. A null state value is a gap, an import that
// could not state it, not a change: the framework's RequiresReplace would
// replace an imported cluster for it.
func stringRequiresReplaceIfRecorded() planmodifier.String {
	const desc = "Changing the value replaces the cluster."
	return stringplanmodifier.RequiresReplaceIf(
		func(
			_ context.Context,
			req planmodifier.StringRequest,
			resp *stringplanmodifier.RequiresReplaceIfFuncResponse,
		) {
			resp.RequiresReplace = !req.StateValue.IsNull()
		},
		desc,
		desc,
	)
}

// boolRequiresReplaceIfRecorded is stringRequiresReplaceIfRecorded for a bool.
func boolRequiresReplaceIfRecorded() planmodifier.Bool {
	const desc = "Changing the value replaces the cluster."
	return boolplanmodifier.RequiresReplaceIf(
		func(
			_ context.Context,
			req planmodifier.BoolRequest,
			resp *boolplanmodifier.RequiresReplaceIfFuncResponse,
		) {
			resp.RequiresReplace = !req.StateValue.IsNull()
		},
		desc,
		desc,
	)
}

// mapOrNil is nil for an empty map: an empty spec renders as a null one.
func mapOrNil(m map[string]any) any {
	if len(m) == 0 {
		return nil
	}
	return m
}

// importedClass is the class block a live ClusterClass reads back as.
func importedClass(ctx context.Context, spec *capi.ClassSpec) (types.Object, diag.Diagnostics) {
	var diags diag.Diagnostics
	list := func(l []any) types.Dynamic {
		if l == nil {
			return types.DynamicNull()
		}
		v, d := dynamicFromGo(l)
		diags.Append(d...)
		return v
	}
	m := classModel{
		Name:         stringOrNull(spec.Name),
		Variables:    list(spec.Variables),
		Patches:      list(spec.Patches),
		Workers:      types.DynamicNull(),
		Bootstrap:    types.ObjectNull(classBootstrapAttrTypes()),
		ControlPlane: types.ObjectNull(classControlPlaneAttrTypes()),
	}
	if spec.ControlPlaneDeletion != nil || spec.ControlPlaneHealthCheck != nil {
		del, d := dynamicFromGo(mapOrNil(spec.ControlPlaneDeletion))
		diags.Append(d...)
		hc, d := dynamicFromGo(mapOrNil(spec.ControlPlaneHealthCheck))
		diags.Append(d...)
		cp, d := types.ObjectValue(classControlPlaneAttrTypes(), map[string]attr.Value{
			"deletion":     del,
			"health_check": hc,
		})
		diags.Append(d...)
		m.ControlPlane = cp
	}
	if len(spec.Workers) > 0 {
		workers := map[string]any{}
		for name, w := range spec.Workers {
			entry := map[string]any{
				"machine_spec":   w.MachineSpec,
				"bootstrap_spec": w.BootstrapSpec,
			}
			if w.FailureDomain != "" {
				entry["failure_domain"] = w.FailureDomain
			}
			if len(w.Labels) > 0 {
				entry["labels"] = toAnyMap(w.Labels)
			}
			if len(w.Annotations) > 0 {
				entry["annotations"] = toAnyMap(w.Annotations)
			}
			if len(w.Deletion) > 0 {
				entry["deletion"] = w.Deletion
			}
			if len(w.HealthCheck) > 0 {
				entry["health_check"] = w.HealthCheck
			}
			workers[name] = entry
		}
		v, d := dynamicFromGo(workers)
		diags.Append(d...)
		m.Workers = v
	}
	if spec.BootstrapProvider != "" {
		b, d := types.ObjectValueFrom(ctx, classBootstrapAttrTypes(), classBootstrapModel{
			Provider: types.StringValue(spec.BootstrapProvider),
		})
		diags.Append(d...)
		m.Bootstrap = b
	}
	obj, d := types.ObjectValueFrom(ctx, classAttrTypes(), m)
	diags.Append(d...)
	return obj, diags
}

// toAnyMap widens a string map.
func toAnyMap(in map[string]string) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
