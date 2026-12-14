// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var (
	_ datasource.DataSource              = &clusterDataSource{}
	_ datasource.DataSourceWithConfigure = &clusterDataSource{}
)

// NewClusterDataSource returns the capi_cluster data source.
func NewClusterDataSource() datasource.DataSource {
	return &clusterDataSource{}
}

// clusterDataSource reads a Cluster on the management cluster the provider
// block names: its conditions and the describe tree, the way `clusterctl
// describe cluster` shows them.
type clusterDataSource struct {
	pd *providerData
}

// clusterDataSourceModel is the capi_cluster data source model.
type clusterDataSourceModel struct {
	Cluster                 types.Object `tfsdk:"cluster"` // clusterRefModel
	Phase                   types.String `tfsdk:"phase"`
	Endpoint                types.String `tfsdk:"endpoint"`
	KubernetesVersion       types.String `tfsdk:"kubernetes_version"`
	ControlPlaneInitialized types.Bool   `tfsdk:"control_plane_initialized"`
	Available               types.Bool   `tfsdk:"available"`
	Paused                  types.Bool   `tfsdk:"paused"`
	Conditions              types.List   `tfsdk:"conditions"`
	Description             types.String `tfsdk:"description"`
	Machines                types.List   `tfsdk:"machines"` // clusterMachineModel
	Pools                   types.List   `tfsdk:"pools"`    // clusterPoolModel
}

// clusterMachineModel is one of the cluster's Machines.
type clusterMachineModel struct {
	Name  types.String `tfsdk:"name"`
	Phase types.String `tfsdk:"phase"`
}

func clusterMachineAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"name": types.StringType, "phase": types.StringType}
}

// clusterPoolModel is one of the cluster's MachineDeployments: a node pool.
type clusterPoolModel struct {
	Name              types.String `tfsdk:"name"`
	MachineDeployment types.String `tfsdk:"machine_deployment"`
	Replicas          types.Int64  `tfsdk:"replicas"`
	ReadyReplicas     types.Int64  `tfsdk:"ready_replicas"`
}

func clusterPoolAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"name":               types.StringType,
		"machine_deployment": types.StringType,
		"replicas":           types.Int64Type,
		"ready_replicas":     types.Int64Type,
	}
}

// conditionModel is one status condition.
type conditionModel struct {
	Type    types.String `tfsdk:"type"`
	Status  types.String `tfsdk:"status"`
	Reason  types.String `tfsdk:"reason"`
	Message types.String `tfsdk:"message"`
}

func conditionAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"type":    types.StringType,
		"status":  types.StringType,
		"reason":  types.StringType,
		"message": types.StringType,
	}
}

func (d *clusterDataSource) Metadata(
	_ context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_cluster"
}

func (d *clusterDataSource) Schema(
	_ context.Context,
	_ datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Cluster, read through its management cluster: its phase, endpoint, conditions and the `clusterctl describe cluster` tree.",
		Attributes: map[string]schema.Attribute{
			"cluster": clusterRefDataSourceAttribute(clusterRefDescription),
			"phase": schema.StringAttribute{
				MarkdownDescription: "`status.phase`.",
				Computed:            true,
			},
			"endpoint": schema.StringAttribute{
				MarkdownDescription: "API server URL from `spec.controlPlaneEndpoint`.",
				Computed:            true,
			},
			"kubernetes_version": schema.StringAttribute{
				MarkdownDescription: "`spec.topology.version` when the cluster uses a ClusterClass.",
				Computed:            true,
			},
			"control_plane_initialized": schema.BoolAttribute{
				MarkdownDescription: "The `ControlPlaneInitialized` condition.",
				Computed:            true,
			},
			"available": schema.BoolAttribute{
				MarkdownDescription: "The `Available` (v1beta2) or `Ready` (v1beta1) condition.",
				Computed:            true,
			},
			"paused": schema.BoolAttribute{
				MarkdownDescription: "`spec.paused`.",
				Computed:            true,
			},
			"conditions": schema.ListNestedAttribute{
				MarkdownDescription: "`status.conditions`.",
				Computed:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"type":    schema.StringAttribute{Computed: true},
						"status":  schema.StringAttribute{Computed: true},
						"reason":  schema.StringAttribute{Computed: true},
						"message": schema.StringAttribute{Computed: true},
					},
				},
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "The rendered object tree.",
				Computed:            true,
			},
			"machines": schema.ListNestedAttribute{
				MarkdownDescription: "The cluster's Machines by name, with `status.phase`.",
				Computed:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name":  schema.StringAttribute{Computed: true},
						"phase": schema.StringAttribute{Computed: true},
					},
				},
			},
			"pools": schema.ListNestedAttribute{
				MarkdownDescription: "The cluster's MachineDeployments (node pools): the topology entry name, the MachineDeployment, desired and ready replicas.",
				Computed:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name":               schema.StringAttribute{Computed: true},
						"machine_deployment": schema.StringAttribute{Computed: true},
						"replicas":           schema.Int64Attribute{Computed: true},
						"ready_replicas":     schema.Int64Attribute{Computed: true},
					},
				},
			},
		},
	}
}

func (d *clusterDataSource) Configure(
	_ context.Context,
	req datasource.ConfigureRequest,
	resp *datasource.ConfigureResponse,
) {
	if req.ProviderData == nil {
		return
	}
	pd, ok := req.ProviderData.(*providerData)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf("Expected *providerData, got: %T.", req.ProviderData),
		)
		return
	}
	d.pd = pd
}

func (d *clusterDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	var data clusterDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ref, connection, diags := readClusterRef(ctx, data.Cluster)
	resp.Diagnostics.Append(diags...)
	if diags.HasError() {
		return
	}
	name, namespace := ref.Name.ValueString(), ref.Namespace.ValueString()
	conn, cleanup, err := connection.open(ctx, name, time.Hour)
	defer cleanup()
	if err != nil {
		resp.Diagnostics.AddError("Cluster connection", err.Error())
		return
	}
	applier := capi.NewDynamicApplier()
	obj, err := applier.Get(ctx, conn.Cluster, name, namespace)
	if errors.Is(err, capi.ErrClusterNotFound) {
		resp.Diagnostics.AddError(
			"Cluster not found",
			fmt.Sprintf(
				"Cluster %s/%s does not exist on the management cluster.",
				namespace,
				name,
			),
		)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading cluster", err.Error())
		return
	}
	resp.Diagnostics.Append(populateClusterStatus(ctx, &data, obj)...)
	machines, deployments, err := listClusterMembers(ctx, conn.Cluster, obj)
	if err != nil {
		resp.Diagnostics.AddWarning("Machines unavailable", err.Error())
	}
	resp.Diagnostics.Append(populateClusterMembers(ctx, &data, machines, deployments)...)

	description, err := capi.NewClusterctlInfoRetriever("").
		Describe(ctx, conn.Cluster, name, namespace)
	if err != nil {
		resp.Diagnostics.AddWarning("Describe unavailable", err.Error())
	}
	data.Description = stringOrNull(description)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// populateClusterStatus fills the status attributes from a Cluster object.
func populateClusterStatus(
	ctx context.Context,
	data *clusterDataSourceModel,
	obj *unstructured.Unstructured,
) (diags diag.Diagnostics) {
	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	data.Phase = stringOrNull(phase)
	data.Endpoint = stringOrNull(clusterEndpointURL(obj))
	version, _, _ := unstructured.NestedString(obj.Object, "spec", "topology", "version")
	data.KubernetesVersion = stringOrNull(version)
	paused, _, _ := unstructured.NestedBool(obj.Object, "spec", "paused")
	data.Paused = types.BoolValue(paused)

	var conds []conditionModel
	initialized, available := false, false
	raw, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range raw {
		m, ok := c.(map[string]any)
		if !ok {
			continue
		}
		typ, _, _ := unstructured.NestedString(m, "type")
		status, _, _ := unstructured.NestedString(m, "status")
		reason, _, _ := unstructured.NestedString(m, "reason")
		message, _, _ := unstructured.NestedString(m, "message")
		conds = append(
			conds,
			conditionModel{
				Type:    types.StringValue(typ),
				Status:  types.StringValue(status),
				Reason:  stringOrNull(reason),
				Message: stringOrNull(message),
			},
		)
		if status == "True" {
			switch typ {
			case "ControlPlaneInitialized":
				initialized = true
			case "Available", "Ready":
				available = true
			}
		}
	}
	data.ControlPlaneInitialized = types.BoolValue(initialized)
	data.Available = types.BoolValue(available)
	list, d := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: conditionAttrTypes()}, conds)
	diags = append(diags, d...)
	if conds == nil {
		list = types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()})
	}
	data.Conditions = list
	return diags
}

// clusterEndpointURL renders spec.controlPlaneEndpoint as a URL, or "".
func clusterEndpointURL(obj *unstructured.Unstructured) string {
	host, _, _ := unstructured.NestedString(obj.Object, "spec", "controlPlaneEndpoint", "host")
	if host == "" {
		return ""
	}
	port, _, _ := unstructured.NestedInt64(obj.Object, "spec", "controlPlaneEndpoint", "port")
	if port == 0 {
		port = 6443
	}
	return fmt.Sprintf("https://%s:%d", host, port)
}

// clusterNameSelector selects a cluster's Machines and MachineDeployments.
const clusterNameSelector = "cluster.x-k8s.io/cluster-name="

// listClusterMembers lists the Machines and MachineDeployments of the
// Cluster obj, at its API version.
func listClusterMembers(
	ctx context.Context,
	mgmt *capi.Cluster,
	obj *unstructured.Unstructured,
) ([]unstructured.Unstructured, []unstructured.Unstructured, error) {
	client, err := capi.NewObjectClient(mgmt, capi.DefaultFieldManager)
	if err != nil {
		return nil, nil, err
	}
	gv := obj.GroupVersionKind().GroupVersion()
	selector := clusterNameSelector + obj.GetName()
	machines, err := client.List(ctx, gv.WithKind("Machine"), obj.GetNamespace(), selector)
	if err != nil {
		return nil, nil, err
	}
	deployments, err := client.List(
		ctx, gv.WithKind("MachineDeployment"), obj.GetNamespace(), selector,
	)
	return machines, deployments, err
}

// populateClusterMembers fills machines (by name, with their phase) and
// pools (by topology entry, else MachineDeployment name).
func populateClusterMembers(
	ctx context.Context,
	data *clusterDataSourceModel,
	machines, deployments []unstructured.Unstructured,
) diag.Diagnostics {
	var diags diag.Diagnostics
	ms := make([]clusterMachineModel, 0, len(machines))
	for _, m := range machines {
		phase, _, _ := unstructured.NestedString(m.Object, "status", "phase")
		ms = append(ms, clusterMachineModel{
			Name:  types.StringValue(m.GetName()),
			Phase: stringOrNull(phase),
		})
	}
	sort.Slice(
		ms,
		func(i, j int) bool { return ms[i].Name.ValueString() < ms[j].Name.ValueString() },
	)
	list, d := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: clusterMachineAttrTypes()}, ms)
	diags.Append(d...)
	data.Machines = list

	pools := make([]clusterPoolModel, 0, len(deployments))
	for _, md := range deployments {
		name := md.GetLabels()[topologyDeploymentLabel]
		if name == "" {
			name = md.GetName()
		}
		replicas, _, _ := unstructured.NestedInt64(md.Object, "spec", "replicas")
		ready, _, _ := unstructured.NestedInt64(md.Object, "status", "readyReplicas")
		pools = append(pools, clusterPoolModel{
			Name:              types.StringValue(name),
			MachineDeployment: types.StringValue(md.GetName()),
			Replicas:          types.Int64Value(replicas),
			ReadyReplicas:     types.Int64Value(ready),
		})
	}
	sort.Slice(pools, func(i, j int) bool {
		return pools[i].Name.ValueString() < pools[j].Name.ValueString()
	})
	list, d = types.ListValueFrom(ctx, types.ObjectType{AttrTypes: clusterPoolAttrTypes()}, pools)
	diags.Append(d...)
	data.Pools = list
	return diags
}
