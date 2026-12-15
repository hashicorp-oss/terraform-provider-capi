// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/structured-merge-diff/v6/fieldpath"
)

// hardwareV1alpha2 is the Tinkerbell Hardware a stack's machines are.
var hardwareV1alpha2 = k8sschema.GroupVersionKind{
	Group:   "tinkerbell.org",
	Version: "v1alpha2",
	Kind:    "Hardware",
}

// nodePoolLifecycle names the pool's parts for the shared Create/Update
// sequence. A pool keeps no observations and no last_operation.
var nodePoolLifecycle = lifecycle[nodePoolResourceModel]{
	subject: func(ctx context.Context, m *nodePoolResourceModel) string {
		return fmt.Sprintf(
			"node pool %s/%s/%s",
			clusterRefNamespace(ctx, m.Cluster),
			clusterRefName(ctx, m.Cluster),
			m.Name.ValueString(),
		)
	},
	identity: func(ctx context.Context, m *nodePoolResourceModel) any {
		return nodePoolIdentity(ctx, m)
	},
	timeouts: func(m *nodePoolResourceModel) timeouts.Value { return m.Timeouts },
}

func nodePoolIdentity(ctx context.Context, m *nodePoolResourceModel) nodeGroupIdentityModel {
	return nodeGroupIdentity(
		types.StringValue(clusterRefNamespace(ctx, m.Cluster)),
		types.StringValue(clusterRefName(ctx, m.Cluster)),
		m.Name,
	)
}

func (r *nodePoolResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var config nodePoolResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	passwords, d := bmcPasswordsToSend(ctx, config.Machines, nil)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	runCreate(ctx, req, resp, nodePoolLifecycle,
		func(ctx context.Context, data *nodePoolResourceModel, diags *diag.Diagnostics) {
			r.applyModel(ctx, data, passwords, nil, resp.Private, nil, diags)
		})
}

func (r *nodePoolResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var config, state nodePoolResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	passwords, d := bmcPasswordsToSend(ctx, config.Machines, &state.Machines)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	runUpdate(ctx, req, resp, nodePoolLifecycle,
		func(
			ctx context.Context,
			data *nodePoolResourceModel,
			takeOver *capi.TakeOverReport,
			diags *diag.Diagnostics,
		) {
			r.applyModel(
				ctx,
				data,
				passwords,
				droppedMachines(state, *data),
				resp.Private,
				takeOver,
				diags,
			)
		})
}

// droppedMachines are the machines the prior state has and the plan does
// not.
func droppedMachines(state, plan nodePoolResourceModel) []string {
	var out []string
	for name := range state.Machines.Elements() {
		if _, ok := plan.Machines.Elements()[name]; !ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// applyModel opens the cluster, applies the pool and fills id and
// object_name.
func (r *nodePoolResource) applyModel(
	ctx context.Context,
	data *nodePoolResourceModel,
	passwords map[string]string,
	dropped []string,
	private privateReadWriter,
	takeOver *capi.TakeOverReport,
	diags *diag.Diagnostics,
) {
	in, d := nodePoolInputsFrom(ctx, data, passwords)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	in.Dropped = dropped
	client, cleanup, d := openObjectClient(ctx, data.Cluster)
	defer cleanup()
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	rec, d := loadTemplateRecord(ctx, private)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	objectName, err := r.apply(ctx, client, in, rec, takeOver)
	diags.Append(saveTemplateRecord(ctx, private, rec)...)
	if err != nil {
		diags.AddError("Applying node pool "+in.Name, err.Error())
		return
	}
	data.Class = types.StringValue(in.Spec.Class)
	data.ID = types.StringValue(fmt.Sprintf("%s/%s/%s", in.Namespace, in.Cluster, in.Name))
	data.ObjectName = types.StringValue(objectName)
}

// poolCluster is what a pool reads from its cluster before it applies.
type poolCluster struct {
	catalog  *capi.KindCatalog
	cluster  *unstructured.Unstructured
	class    *unstructured.Unstructured
	classGVK k8sschema.GroupVersionKind
	stack    capi.Stack
	stackCtx capi.StackCluster
}

// readPoolCluster reads the pool's Cluster, its ClusterClass and the
// control plane's machine template, and the stack they were rendered with.
func readPoolCluster(
	ctx context.Context,
	client *capi.ObjectClient,
	namespace, name string,
) (poolCluster, error) {
	var pc poolCluster
	var err error
	if pc.catalog, err = client.Catalog(ctx); err != nil {
		return pc, err
	}
	clusterGVK, err := coreKind(pc.catalog, "Cluster")
	if err != nil {
		return pc, err
	}
	if pc.cluster, err = client.Get(ctx, clusterGVK, namespace, name); err != nil {
		return pc, fmt.Errorf("reading Cluster %s/%s: %w", namespace, name, err)
	}
	className, classNamespace := clusterClassRef(pc.cluster)
	if className == "" {
		return pc, fmt.Errorf(
			"cluster %s/%s has no ClusterClass: a node pool is a worker class of one",
			namespace, name,
		)
	}
	if classNamespace == "" {
		classNamespace = namespace
	}
	pc.classGVK = clusterGVK
	pc.classGVK.Kind = "ClusterClass"
	if pc.class, err = client.Get(ctx, pc.classGVK, classNamespace, className); err != nil {
		return pc, fmt.Errorf("reading ClusterClass %s/%s: %w", classNamespace, className, err)
	}
	var cpMT *unstructured.Unstructured
	if ref, ok, _ := unstructured.NestedMap(
		pc.class.Object, "spec", "controlPlane", "machineInfrastructure", "templateRef",
	); ok {
		if cpMT, err = getRef(ctx, client, ref, classNamespace); err != nil {
			return pc, err
		}
	}
	pc.stack, pc.stackCtx, err = capi.StackFromLive(pc.cluster, pc.class, cpMT, pc.catalog)
	return pc, err
}

// getRef reads the object a templateRef names; nil when it is gone.
func getRef(
	ctx context.Context,
	client *capi.ObjectClient,
	ref map[string]any,
	namespace string,
) (*unstructured.Unstructured, error) {
	apiVersion, _ := ref["apiVersion"].(string)
	kind, _ := ref["kind"].(string)
	name, _ := ref["name"].(string)
	gv, err := k8sschema.ParseGroupVersion(apiVersion)
	if err != nil {
		return nil, fmt.Errorf("template reference %s %s: %w", kind, name, err)
	}
	obj, err := client.Get(ctx, gv.WithKind(kind), namespace, name)
	if errors.Is(err, capi.ErrObjectNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s %s/%s: %w", kind, namespace, name, err)
	}
	return obj, nil
}

// apply applies a pool in the order design §5.3 gives (a create is the
// reverse of a delete): its templates, its worker class entry, its machines,
// its topology entry; then it waits for the MachineDeployment the topology
// controller realises and returns its name. Every apply is unforced and
// under the pool's own manager; each entry is then released from the
// cluster's manager, which co-owns it on a cluster the v6 provider or an
// earlier v7 apply wrote (B1). rec carries the pool's templates across
// applies, so a replaced revision is deleted once nothing uses it.
func (r *nodePoolResource) apply(
	ctx context.Context,
	client *capi.ObjectClient,
	in nodePoolInputs,
	rec *templateRecord,
	takeOver *capi.TakeOverReport,
) (string, error) {
	live, err := readPoolCluster(ctx, client, in.Namespace, in.Cluster)
	if err != nil {
		return "", err
	}
	if in.Spec.Class == capi.PlaceholderWorkerClass {
		return "", fmt.Errorf("the worker class %s is the stack's", capi.PlaceholderWorkerClass)
	}
	pool := client.WithFieldManager(nodePoolFieldManager(in.Name))
	if takeOver != nil {
		pool = pool.WithTakeOver(takeOver)
	}

	// The templates, under the names the live entry uses while their specs
	// are the same.
	var liveTemplates []*unstructured.Unstructured
	for _, ref := range capi.ClassEntryTemplateRefs(live.class, in.Spec.Class) {
		t, err := getRef(ctx, client, ref, in.Namespace)
		if err != nil {
			return "", err
		}
		liveTemplates = append(liveTemplates, t)
	}
	recorded, err := capi.RecordedFromClassEntry(live.class, in.Spec.Class, liveTemplates)
	if err != nil {
		return "", err
	}
	if len(rec.Current) == 0 {
		rec.Current = recorded
	}
	rendered, err := capi.RenderPoolClass(
		ctx, live.catalog, live.stack, live.stackCtx, in.Spec, recorded, in.Templates,
	)
	if err != nil {
		return "", err
	}
	for i := range rendered.Templates {
		if _, err := pool.Apply(ctx, &rendered.Templates[i], false); err != nil {
			return "", fmt.Errorf("applying %s %s: %w",
				rendered.Templates[i].GetKind(), rendered.Templates[i].GetName(), err)
		}
	}
	rec.apply(rendered.Used)

	// The worker class entry.
	classPatch := newObject(
		live.classGVK,
		live.class.GetNamespace(),
		live.class.GetName(),
		nil,
		nil,
	)
	classPatch.Object["spec"] = map[string]any{
		"workers": map[string]any{"machineDeployments": []any{rendered.Entry}},
	}
	applied, err := pool.Apply(ctx, classPatch, false)
	if err != nil {
		return "", fmt.Errorf("applying worker class %s: %w", in.Spec.Class, err)
	}
	if _, err := client.ReleaseEntry(
		ctx, live.classGVK, live.class.GetNamespace(), live.class.GetName(),
		capi.DefaultFieldManager, classEntryPath(in.Spec.Class),
	); err != nil {
		return "", err
	}
	if err := removePlaceholder(ctx, client, live.catalog, applied); err != nil {
		return "", err
	}

	// The machines.
	if err := applyPoolMachines(ctx, client, pool, in, live.cluster); err != nil {
		return "", err
	}

	// The topology entry.
	variables, err := live.stack.PoolVariables(in.Variables)
	if err != nil {
		return "", err
	}
	group := in.topologyInputs(live.cluster.GroupVersionKind().Version, variables)
	_, patch := renderTopologyEntry(group)
	if _, err := pool.Apply(ctx, patch, false); err != nil {
		return "", fmt.Errorf("applying topology entry %s: %w", in.Name, err)
	}
	clusterGVK := live.cluster.GroupVersionKind()
	releasing := []string{capi.DefaultFieldManager}
	if takeOver != nil {
		// After an import or a move from capi_machine_deployment: the v6
		// group's own manager, which takeover leaves alone (ownManager).
		releasing = append(releasing, nodeGroupFieldManager(in.Name))
	}
	for _, manager := range releasing {
		if _, err := client.ReleaseEntry(
			ctx, clusterGVK, in.Namespace, in.Cluster, manager, topologyEntryPath(in.Name),
		); err != nil {
			return "", err
		}
	}

	// Dropped machines, after the entry that carries the new replica count:
	// one a Machine still runs on stays until the scale-down frees it.
	if err := releaseOrDeleteMachines(
		ctx, client, in.Namespace, nodePoolFieldManager(in.Name), in.Dropped,
	); err != nil {
		return "", err
	}

	// Replaced templates go once no MachineSet uses them.
	if len(rec.Retired) > 0 {
		kept, err := capi.CollectRetiredTemplates(
			ctx,
			client,
			live.catalog,
			in.Namespace,
			rec.Retired,
		)
		if err == nil {
			rec.Retired = kept
		}
	}

	mdGVK := clusterGVK
	mdGVK.Kind = "MachineDeployment"
	timeout := remaining(ctx, 30*time.Minute)
	md, err := waitTopologyDeployment(
		ctx, client, mdGVK, group,
		fmt.Sprintf("%s=%s,%s=%s", clusterNameLabel, in.Cluster, topologyDeploymentLabel, in.Name),
		capi.WaitDeadline(ctx, timeout), timeout,
	)
	if err != nil {
		return "", err
	}
	return md.GetName(), nil
}

// removePlaceholder removes the stack's placeholder worker class from class
// now that it holds a pool's: the placeholder only keeps the stack's "*"
// worker patches matched while the class has no other worker class (left by
// the cluster's create or by the last pool's delete). Its templates go when
// nothing else uses them; one that cannot go yet only lingers.
func removePlaceholder(
	ctx context.Context,
	client *capi.ObjectClient,
	catalog *capi.KindCatalog,
	class *unstructured.Unstructured,
) error {
	refs, err := client.RemoveWorkerEntry(ctx, class, capi.PlaceholderWorkerClass)
	if err != nil || len(refs) == 0 {
		return err
	}
	var templates []capi.RecordedTemplate
	for _, ref := range refs {
		templates = appendTemplateRef(templates, ref)
	}
	_, _ = capi.CollectRetiredTemplates(ctx, client, catalog, class.GetNamespace(), templates)
	return nil
}

// applyPoolMachines applies each machine's BMC Secret and Hardware; only a
// Hardware that does not exist yet carries the network seed (B2).
func applyPoolMachines(
	ctx context.Context,
	client, pool *capi.ObjectClient,
	in nodePoolInputs,
	cluster *unstructured.Unstructured,
) error {
	if len(in.Machines) == 0 {
		return nil
	}
	seed, recorded, err := capi.NodeNetworkFromLive(cluster)
	if err != nil {
		return err
	}
	for _, m := range in.Machines {
		live, err := client.Get(ctx, hardwareV1alpha2, in.Namespace, m.Name)
		if errors.Is(err, capi.ErrObjectNotFound) {
			live, err = nil, nil
		}
		if err != nil {
			return fmt.Errorf("reading Hardware %s/%s: %w", in.Namespace, m.Name, err)
		}
		if live == nil && m.IP != "" && !recorded {
			return fmt.Errorf(
				"machine %s pins %s, but cluster %s/%s records no node network (%s) to seed it with: apply its capi_cluster first",
				m.Name,
				m.IP,
				in.Namespace,
				in.Cluster,
				capi.NodeNetworkAnnotation,
			)
		}
		objs, err := capi.MachineObjects(in.Namespace, in.Cluster, m, seed, live)
		if err != nil {
			return err
		}
		for i := range objs {
			if _, err := pool.Apply(ctx, &objs[i], false); err != nil {
				return fmt.Errorf("applying %s %s: %w", objs[i].GetKind(), objs[i].GetName(), err)
			}
		}
	}
	return capi.ApplyCredentials(ctx, pool, in.Namespace, in.Machines)
}

// topologyInputs are the node-group inputs of the pool's topology entry.
func (in nodePoolInputs) topologyInputs(coreVersion string, variables []any) nodeGroupInputs {
	group := nodeGroupInputs{
		Cluster:        in.Cluster,
		Namespace:      in.Namespace,
		Name:           in.Name,
		CoreVersion:    coreVersion,
		Class:          in.Spec.Class,
		Replicas:       in.Replicas,
		AutoscalingMin: in.AutoscalingMin,
		AutoscalingMax: in.AutoscalingMax,
		Strategy:       in.Strategy,
		MaxSurge:       in.MaxSurge,
		MaxUnavailable: in.MaxUnavailable,
	}
	for _, v := range variables {
		m, _ := v.(map[string]any)
		if name, _ := m["name"].(string); name != "" {
			if group.Variables == nil {
				group.Variables = map[string]any{}
			}
			group.Variables[name] = m["value"]
		}
	}
	return group
}

// classEntryPath is a worker class entry of a ClusterClass.
func classEntryPath(class string) fieldpath.Path {
	return fieldpath.MakePathOrDie(
		"spec", "workers", "machineDeployments", fieldpath.KeyByFields("class", class),
	)
}

// topologyEntryPath is a topology entry of a Cluster.
func topologyEntryPath(name string) fieldpath.Path {
	return fieldpath.MakePathOrDie(
		"spec", "topology", "workers", "machineDeployments", fieldpath.KeyByFields("name", name),
	)
}

func (r *nodePoolResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	var data nodePoolResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(setIdentity(ctx, resp.Identity, nodePoolIdentity(ctx, &data))...)
	// Imported before capi_cluster created the cluster's token: the state
	// is the import's until the first apply records the configured ref.
	if refConnectionMissing(
		ctx,
		data.Cluster,
		"capi_node_pool "+data.ID.ValueString(),
		&resp.Diagnostics,
	) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
		return
	}
	client, cleanup, d := openObjectClient(ctx, data.Cluster)
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	namespace, cluster := clusterRefNamespace(ctx, data.Cluster), clusterRefName(ctx, data.Cluster)
	catalog, err := client.Catalog(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Reading node pool", err.Error())
		return
	}
	clusterGVK, err := coreKind(catalog, "Cluster")
	if err != nil {
		resp.Diagnostics.AddError("Reading node pool", err.Error())
		return
	}
	live, err := client.Get(ctx, clusterGVK, namespace, cluster)
	if errors.Is(err, capi.ErrObjectNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading node pool", err.Error())
		return
	}
	entry := findTopologyEntry(live, data.Name.ValueString())
	if entry == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	// Only what the configuration states is refreshed: the class, and the
	// count unless the autoscaler owns it.
	if class, _ := entry["class"].(string); class != "" {
		data.Class = types.StringValue(class)
	}
	if !data.Replicas.IsNull() && data.Autoscaling.IsNull() {
		if n, ok, _ := unstructured.NestedInt64(entry, "replicas"); ok {
			data.Replicas = types.Int64Value(n)
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
