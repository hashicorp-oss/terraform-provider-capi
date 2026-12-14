// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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

// importedLive is what an import reads from the live cluster: its version
// and network, the stack it was rendered from with the control planes'
// machines, the record of its own templates and their kinds, and the
// connection its root credential gives (endpoint and secrets, proven).
type importedLive struct {
	KubernetesVersion string
	Network           capi.NetworkConfig
	Stack             capi.TinkerbellTalosStack
	Machines          []capi.StackMachine
	Recorded          map[string]capi.RecordedTemplate
	Kinds             map[string]string
	Hosted            connectionModel
}

// importedCluster reads what an import puts in state from the cluster conn
// reaches: the stack the live class reads back as, checked by a re-render
// of the cluster's own objects (design §5.4), and the root credential that
// reaches it as its own management cluster. A variable so tests import
// without a cluster.
var importedCluster = func(
	ctx context.Context,
	conn connectionModel,
	namespace, name string,
) (*importedLive, diag.Diagnostics) {
	var diags diag.Diagnostics
	client, cleanup, d := openImportClient(ctx, conn, name)
	defer cleanup()
	diags.Append(d...)
	if diags.HasError() {
		return nil, diags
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
		return nil, diags
	}
	if err != nil {
		diags.AddError("Reading the cluster", err.Error())
		return nil, diags
	}
	stack, machines, err := live.TinkerbellTalosInputs(ctx, client)
	if err != nil {
		diags.AddError("Reading the cluster", err.Error())
		return nil, diags
	}
	recorded, kinds, err := live.StackRecord(stack)
	if err != nil {
		diags.AddError(
			"Imported cluster does not match its stack",
			err.Error()+"\n\nThe first apply would render these objects otherwise. "+
				"Bring the live objects back to what the stack renders, or leave the cluster unmanaged.",
		)
		return nil, diags
	}
	hosted, err := importedHosted(ctx, conn, namespace, name)
	if err != nil {
		diags.AddError(
			"Cluster is not self-hosted",
			fmt.Sprintf(
				"Cluster %s/%s cannot be imported: %s. "+
					"Schema 7 imports a cluster that holds its own Cluster object, reached through its root credential "+
					"(the <name>-talos bundle or the <name>-ca key pair); "+
					"name a kubeconfig context of the cluster itself in the import ID.",
				namespace, name, err,
			),
		)
		return nil, diags
	}
	in := &importedLive{
		Network:  capi.ReadNetwork(live.Cluster),
		Stack:    stack,
		Machines: machines,
		Recorded: recorded,
		Kinds:    kinds,
		Hosted:   hosted,
	}
	in.KubernetesVersion, _, _ = unstructured.NestedString(
		live.Cluster.Object, "spec", "topology", "version",
	)
	return in, diags
}

// importedHosted is the root-credential connection of a cluster that
// manages itself, found through conn and proven; an error says why there
// is none. A variable so tests import without a cluster.
var importedHosted = provenSelfHosted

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

// ImportState imports a cluster by `[namespace/]name[@<context>]` through
// the kubeconfig context the ID names (KUBE_CONFIG_PATH, else
// ~/.kube/config), as self-hosted (design §5.4): the stack its class reads
// back as, its control planes' machines, no management and no bootstrap,
// phase ready, and the root credential that reaches it. A cluster that
// cannot be read, that a re-render would change, or that does not manage
// itself is an import error.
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

	in, d := importedCluster(ctx, conn, namespace, name)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	data, d := importedStackModel(ctx, namespace, name, in)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The cluster's templates keep their live names until their specs
	// change, and its objects their kinds.
	resp.Diagnostics.Append(saveTemplateRecord(
		ctx,
		resp.Private,
		&templateRecord{Current: in.Recorded, Kinds: in.Kinds},
	)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(markImported(ctx, resp.Private)...)
	resp.Diagnostics.Append(saveManagesItself(ctx, resp.Private, true)...)
	resp.Diagnostics.Append(
		setIdentity(
			ctx,
			resp.Identity,
			namespacedIdentity(types.StringValue(namespace), types.StringValue(name)),
		)...)
}

// importedStackModel is the state an import writes: what the canonical
// configuration of the cluster states (design §6), with the stack's
// defaults left out, and what a finished create computes (phase ready, the
// endpoint, the root credential, the ref).
func importedStackModel(
	ctx context.Context,
	namespace, name string,
	in *importedLive,
) (clusterResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	m := nullClusterModel()
	m.ID = types.StringValue(name)
	m.Name, m.Namespace = types.StringValue(name), types.StringValue(namespace)
	m.KubernetesVersion = stringOrNull(in.KubernetesVersion)
	m.Phase = types.StringValue(string(capi.PhaseReady))
	m.Endpoint = in.Hosted.Endpoint
	m.Timeouts = timeoutsNullValue()

	var d diag.Diagnostics
	s := in.Stack
	m.Stack, d = importedStackValue(ctx, s)
	diags.Append(d...)
	m.Network, d = importedNetworkValue(in.Network)
	diags.Append(d...)
	m.Addresses, d = types.ObjectValue(addressesAttrTypes(), map[string]attr.Value{
		"pool": types.ObjectValueMust(addressPoolAttrTypes(), map[string]attr.Value{
			"api_group": types.StringValue(s.Addresses.APIGroup),
			"kind":      types.StringValue(s.Addresses.Kind),
			"name":      types.StringValue(s.Addresses.Name),
		}),
		"range": types.ObjectNull(addressRangeAttrTypes()),
	})
	diags.Append(d...)
	m.ControlPlane, d = importedControlPlaneValue(ctx, s.ControlPlane, in.Machines)
	diags.Append(d...)

	secrets := map[string]string{}
	diags.Append(in.Hosted.Secrets.ElementsAs(ctx, &secrets, false)...)
	m.ProviderSecrets, d = providerSecretsToDynamic(ctx, secrets)
	diags.Append(d...)
	if diags.HasError() {
		return m, diags
	}
	v6, d := v6FromV7(ctx, &m)
	diags.Append(d...)
	diags.Append(setRef(ctx, v6)...)
	m.Ref = v6.Ref
	return m, diags
}

// importedStackValue is stack.tinkerbell_talos for s: the Talos settings
// and the install Task's actions (null when the Task names none).
func importedStackValue(
	ctx context.Context,
	s capi.TinkerbellTalosStack,
) (types.Object, diag.Diagnostics) {
	var diags diag.Diagnostics
	image := types.ObjectNull(talosImageAttrTypes())
	if !reflect.DeepEqual(s.Talos.Image, capi.TalosImage{}) {
		v, d := talosImageValue(ctx, &s.Talos.Image)
		diags.Append(d...)
		image = v
	}
	patches := types.ListNull(types.StringType)
	if len(s.Talos.ConfigPatches) > 0 {
		v, d := types.ListValueFrom(ctx, types.StringType, s.Talos.ConfigPatches)
		diags.Append(d...)
		patches = v
	}
	talos, d := types.ObjectValue(stackTalosAttrTypes(), map[string]attr.Value{
		"version":        stringOrNull(s.Talos.Version),
		"image":          image,
		"config_patches": patches,
	})
	diags.Append(d...)
	actions := types.ObjectNull(tinkerbellActionsAttrTypes())
	if s.Actions != (capi.TinkerbellActions{}) {
		actions, d = types.ObjectValue(tinkerbellActionsAttrTypes(), map[string]attr.Value{
			"repository": types.StringValue(s.Actions.Repository),
			"tag":        types.StringValue(s.Actions.Tag),
		})
		diags.Append(d...)
	}
	tinkerbell, d := types.ObjectValue(stackTinkerbellAttrTypes(), map[string]attr.Value{
		"address": types.StringNull(),
		"actions": actions,
	})
	diags.Append(d...)
	tt, d := types.ObjectValue(tinkerbellTalosAttrTypes(), map[string]attr.Value{
		"talos":      talos,
		"tinkerbell": tinkerbell,
	})
	diags.Append(d...)
	stack, d := types.ObjectValue(stackAttrTypes(), map[string]attr.Value{
		"tinkerbell_talos": tt,
		"docker_kubeadm":   types.ObjectNull(map[string]attr.Type{}),
	})
	diags.Append(d...)
	return stack, diags
}

// importedNetworkValue is network for a live cluster's: its endpoint, pod
// and service ranges; network.nodes is create-only and never read (B2).
func importedNetworkValue(net capi.NetworkConfig) (types.Object, diag.Diagnostics) {
	if net.ControlPlaneEndpoint == nil && len(net.PodCIDRs) == 0 && len(net.ServiceCIDRs) == 0 {
		return types.ObjectNull(clusterNetworkV7AttrTypes()), nil
	}
	endpoint := types.ObjectNull(endpointAttrTypes())
	if ep := net.ControlPlaneEndpoint; ep != nil {
		port := types.Int64Null()
		if ep.Port != 0 {
			port = types.Int64Value(int64(ep.Port))
		}
		endpoint = types.ObjectValueMust(endpointAttrTypes(), map[string]attr.Value{
			"host": types.StringValue(ep.Host),
			"port": port,
		})
	}
	ranges := func(cidrs []string) types.List {
		if len(cidrs) == 0 {
			return types.ListNull(types.StringType)
		}
		return cidrList(cidrs)
	}
	return types.ObjectValue(clusterNetworkV7AttrTypes(), map[string]attr.Value{
		"endpoint": endpoint,
		"pods":     ranges(net.PodCIDRs),
		"services": ranges(net.ServiceCIDRs),
		"nodes":    types.ObjectNull(nodeNetworkAttrTypes()),
	})
}

// importedControlPlaneValue is control_plane for the live control plane:
// its machines and size, and its rollout, health check and deletion bounds
// where they are not the stack's defaults.
func importedControlPlaneValue(
	ctx context.Context,
	cp capi.TinkerbellTalosControlPlane,
	machines []capi.StackMachine,
) (types.Object, diag.Diagnostics) {
	var diags diag.Diagnostics
	machinesValue, d := stackMachinesValue(ctx, machines)
	diags.Append(d...)
	rollout := types.ObjectNull(controlPlaneRolloutAttrTypes())
	if cp.RolloutStrategy != defaultRolloutStrategy {
		rollout, d = types.ObjectValue(controlPlaneRolloutAttrTypes(), map[string]attr.Value{
			"strategy": types.StringValue(cp.RolloutStrategy),
		})
		diags.Append(d...)
	}
	healthCheck := types.ObjectNull(stackHealthCheckAttrTypes())
	if !reflect.DeepEqual(cp.HealthCheck, capi.DefaultControlPlaneHealthCheck()) {
		healthCheck, d = healthCheckValue(ctx, cp.HealthCheck)
		diags.Append(d...)
	}
	deletion := types.ObjectNull(stackDeletionAttrTypes())
	if cp.Deletion != capi.DefaultDeletion() {
		deletion, d = types.ObjectValueFrom(ctx, stackDeletionAttrTypes(), stackDeletionModel{
			DrainTimeout:        durationValueOf(cp.Deletion.DrainTimeout.String()),
			VolumeDetachTimeout: durationValueOf(cp.Deletion.VolumeDetachTimeout.String()),
		})
		diags.Append(d...)
	}
	obj, d := types.ObjectValue(controlPlaneV7AttrTypes(), map[string]attr.Value{
		"machines":     machinesValue,
		"replicas":     types.Int64Value(cp.Replicas),
		"rollout":      rollout,
		"health_check": healthCheck,
		"deletion":     deletion,
	})
	diags.Append(d...)
	return obj, diags
}

// healthCheckValue is a health_check attribute for hc, as readHealthCheck
// reads it back.
func healthCheckValue(ctx context.Context, hc capi.HealthCheck) (types.Object, diag.Diagnostics) {
	var diags diag.Diagnostics
	optional := func(v *int64) types.Int64 {
		if v == nil {
			return types.Int64Null()
		}
		return types.Int64Value(*v)
	}
	remediation, d := types.ObjectValueFrom(ctx, stackRemediationAttrTypes(), stackRemediationModel{
		Enabled:      types.BoolValue(hc.Remediation.Enabled),
		MaxUnhealthy: optional(hc.Remediation.MaxUnhealthy),
		MaxInFlight:  optional(hc.Remediation.MaxInFlight),
	})
	diags.Append(d...)
	obj, d := types.ObjectValueFrom(ctx, stackHealthCheckAttrTypes(), stackHealthCheckModel{
		NodeStartupTimeout: durationValueOf(hc.NodeStartupTimeout.String()),
		UnhealthyTimeout:   durationValueOf(hc.UnhealthyTimeout.String()),
		Remediation:        remediation,
	})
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
// that applied it before, so what the update drops is removed. planned and
// prior, the schema-7 models of plan and state, render through the stack
// (nil: the schema-6 inputs alone).
func (r *clusterResource) adoptImported(
	ctx context.Context,
	plan, state *clusterV6Model,
	planned, prior *clusterResourceModel,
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
		if planned != nil {
			diags.Append(applyStackOptions(ctx, opts, planned, nil, nil)...)
		}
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
	if imported != nil && prior != nil {
		diags.Append(applyStackOptions(ctx, imported, prior, nil, nil)...)
	}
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
