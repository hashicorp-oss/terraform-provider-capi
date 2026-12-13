// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ImportState imports a pool by namespace/cluster/<topology entry>, on the
// kubeconfig context an @<context> suffix names. The state records what the
// configuration that rendered the pool states (design §6), and the first
// update takes the fields over from the managers that applied them before.
func (r *nodePoolResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	importedID, d := importID(ctx, req, nodeGroupImportID)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	namespace, clusterName, name, conn, err := parseNodeGroupImportID(importedID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	client, cleanup, d := openImportClient(ctx, conn, clusterName)
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	ref, d := buildClusterRef(ctx, types.StringValue(clusterName), namespace, conn)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	data, d := importedPoolModel(ctx, client, namespace, clusterName, name)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	data.Cluster = ref
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(setIdentity(ctx, resp.Identity, nodePoolIdentity(ctx, &data))...)
	resp.Diagnostics.Append(markImported(ctx, resp.Private)...)
}

// importedPoolModel reads a pool from its topology entry, its worker class's
// machine template and the Hardware that template selects. Health check and
// deletion bounds stay null: the first update applies the configuration's.
func importedPoolModel(
	ctx context.Context,
	client *capi.ObjectClient,
	namespace, cluster, name string,
) (nodePoolResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	fail := func(err error) (nodePoolResourceModel, diag.Diagnostics) {
		diags.AddError("Reading node pool "+name, err.Error())
		return nodePoolResourceModel{}, diags
	}
	m := nullNodePoolModel()
	m.ID = types.StringValue(fmt.Sprintf("%s/%s/%s", namespace, cluster, name))
	m.Name = types.StringValue(name)

	catalog, err := client.Catalog(ctx)
	if err != nil {
		return fail(err)
	}
	clusterGVK, err := coreKind(catalog, "Cluster")
	if err != nil {
		return fail(err)
	}
	live, err := client.Get(ctx, clusterGVK, namespace, cluster)
	if err != nil {
		return fail(fmt.Errorf("reading Cluster %s/%s: %w", namespace, cluster, err))
	}
	entry := findTopologyEntry(live, name)
	if entry == nil {
		return fail(fmt.Errorf("cluster %s/%s has no topology entry %q", namespace, cluster, name))
	}
	group := readLiveTopologyEntry(entry)
	m.Class = types.StringValue(group.Class)

	class, err := poolClassOf(ctx, client, live, namespace)
	if err != nil {
		return fail(err)
	}
	refs := capi.ClassEntryTemplateRefs(class, group.Class)
	if len(refs) == 0 {
		return fail(fmt.Errorf("cluster %s/%s: its ClusterClass has no worker class %q",
			namespace, cluster, group.Class))
	}
	machineTemplate, err := getRef(ctx, client, refs[0], class.GetNamespace())
	if err != nil {
		return fail(err)
	}
	variant, discovered := capi.PoolSelectorFromLive(machineTemplate)
	m.Variant = stringOrNull(variant)
	m.AllowDiscovered = types.BoolValue(discovered)

	overrides, err := capi.PoolOverridesFromLive(group.Variables)
	if err != nil {
		return fail(fmt.Errorf("topology entry %s: %w", name, err))
	}
	talos, d := poolTalosValue(ctx, overrides)
	diags.Append(d...)
	m.Talos = talos

	replicas, autoscaling, rollout, d := liveScaling(ctx, group)
	diags.Append(d...)
	m.Replicas, m.Autoscaling, m.Rollout = replicas, autoscaling, rollout

	if variant != "" {
		machines, err := importedMachines(ctx, client, namespace, variant)
		if err != nil {
			return fail(err)
		}
		m.Machines = machines
	}

	mdGVK := clusterGVK
	mdGVK.Kind = "MachineDeployment"
	mds, err := client.List(ctx, mdGVK, namespace, fmt.Sprintf("%s=%s,%s=%s",
		clusterNameLabel, cluster, topologyDeploymentLabel, name))
	if err != nil {
		return fail(fmt.Errorf("listing the pool's MachineDeployment: %w", err))
	}
	if len(mds) > 0 {
		m.ObjectName = types.StringValue(mds[0].GetName())
	}
	return m, diags
}

// importedMachines reads the worker Hardware of variant into the machines
// map: no password (write-only) and no credentials_version, so the first
// apply that sets one sends the password.
func importedMachines(
	ctx context.Context,
	client *capi.ObjectClient,
	namespace, variant string,
) (types.Map, error) {
	elem := types.ObjectType{AttrTypes: stackMachineAttrTypes()}
	list, err := client.List(ctx, hardwareV1alpha2, namespace, fmt.Sprintf(
		"tinkerbell.org/role=worker,tinkerbell.org/variant=%s", variant))
	if err != nil {
		return types.MapNull(elem), fmt.Errorf("listing Hardware of variant %s: %w", variant, err)
	}
	if len(list) == 0 {
		return types.MapNull(elem), nil
	}
	out := map[string]stackMachineModel{}
	for i := range list {
		sm, secret := capi.StackMachineFromLive(&list[i])
		model := stackMachineModel{
			MAC:        stringOrNull(sm.MAC),
			IP:         stringOrNull(sm.IP),
			IPXEBinary: stringOrNull(sm.IPXEBinary),
			Disk:       stringOrNull(sm.Disk),
			Arch:       stringOrNull(sm.Arch),
			Variant:    stringOrNull(sm.Variant),
			BMC:        types.ObjectNull(stackBMCAttrTypes()),
		}
		if sm.BMC != nil {
			username, err := bmcUsername(ctx, client, namespace, secret)
			if err != nil {
				return types.MapNull(elem), err
			}
			port := types.Int64Null()
			if sm.BMC.Port > 0 {
				port = types.Int64Value(sm.BMC.Port)
			}
			bmc, d := types.ObjectValueFrom(ctx, stackBMCAttrTypes(), stackBMCModel{
				Host:               stringOrNull(sm.BMC.Host),
				Port:               port,
				Protocol:           types.StringValue(sm.BMC.Protocol),
				InsecureTLS:        types.BoolValue(sm.BMC.InsecureTLS),
				BootMode:           stringOrNull(sm.BMC.BootMode),
				Username:           stringOrNull(username),
				PasswordWO:         types.StringNull(),
				CredentialsVersion: types.Int64Null(),
			})
			if d.HasError() {
				return types.MapNull(elem), diagsError("machines", d)
			}
			model.BMC = bmc
		}
		out[sm.Name] = model
	}
	v, d := types.MapValueFrom(ctx, elem, out)
	if d.HasError() {
		return types.MapNull(elem), diagsError("machines", d)
	}
	return v, nil
}

// bmcUsername reads the username out of a machine's BMC Secret; "" when it
// has none or the Secret is gone. The password is never read.
func bmcUsername(
	ctx context.Context,
	client *capi.ObjectClient,
	namespace, secret string,
) (string, error) {
	if secret == "" {
		return "", nil
	}
	obj, err := client.Get(ctx, secretV1, namespace, secret)
	if errors.Is(err, capi.ErrObjectNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading Secret %s/%s: %w", namespace, secret, err)
	}
	encoded, _, _ := unstructured.NestedString(obj.Object, "data", "username")
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("the username in Secret %s/%s is not base64", namespace, secret)
	}
	return string(raw), nil
}

// poolTalosValue is the talos attribute of a pool's overrides; null when
// it has none.
func poolTalosValue(ctx context.Context, o capi.PoolOverrides) (types.Object, diag.Diagnostics) {
	var diags diag.Diagnostics
	if o.TalosImage == nil && len(o.ConfigPatches) == 0 {
		return types.ObjectNull(poolTalosAttrTypes()), diags
	}
	image, d := talosImageValue(ctx, o.TalosImage)
	diags.Append(d...)
	patches := types.ListNull(types.StringType)
	if len(o.ConfigPatches) > 0 {
		patches, d = types.ListValueFrom(ctx, types.StringType, o.ConfigPatches)
		diags.Append(d...)
	}
	v, d := types.ObjectValueFrom(ctx, poolTalosAttrTypes(), poolTalosModel{
		Image:         image,
		ConfigPatches: patches,
	})
	diags.Append(d...)
	return v, diags
}

// talosImageValue is a talos image attribute; null for none.
func talosImageValue(ctx context.Context, img *capi.TalosImage) (types.Object, diag.Diagnostics) {
	var diags diag.Diagnostics
	if img == nil {
		return types.ObjectNull(talosImageAttrTypes()), diags
	}
	list := func(in []string) types.List {
		if len(in) == 0 {
			return types.ListNull(types.StringType)
		}
		v, d := types.ListValueFrom(ctx, types.StringType, in)
		diags.Append(d...)
		return v
	}
	overlay := types.ObjectNull(talosOverlayAttrTypes())
	if img.Overlay != nil {
		v, d := types.ObjectValueFrom(ctx, talosOverlayAttrTypes(), talosOverlayModel{
			Name:  types.StringValue(img.Overlay.Name),
			Image: types.StringValue(img.Overlay.Image),
		})
		diags.Append(d...)
		overlay = v
	}
	v, d := types.ObjectValueFrom(ctx, talosImageAttrTypes(), talosImageModel{
		Extensions:      list(img.Extensions),
		ExtraKernelArgs: list(img.ExtraKernelArgs),
		Bootloader:      stringOrNull(img.Bootloader),
		Overlay:         overlay,
	})
	diags.Append(d...)
	return v, diags
}
