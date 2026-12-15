// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

var secretV1 = k8sschema.GroupVersionKind{Version: "v1", Kind: "Secret"}

func (r *nodePoolResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	runDelete(ctx, req, resp, nodePoolLifecycle,
		func(ctx context.Context, data *nodePoolResourceModel, diags *diag.Diagnostics) {
			in, d := nodePoolInputsFrom(ctx, data, nil)
			diags.Append(d...)
			if diags.HasError() {
				return
			}
			client, cleanup, d := openObjectClient(ctx, data.Cluster)
			defer cleanup()
			diags.Append(d...)
			if diags.HasError() {
				return
			}
			rec, d := loadTemplateRecord(ctx, req.Private)
			diags.Append(d...)
			if diags.HasError() {
				return
			}
			err := r.delete(ctx, client, in, data.ObjectName.ValueString(), rec)
			if err != nil {
				diags.AddError("Deleting node pool "+in.Name, err.Error())
			}
		})
}

// delete removes a pool in the reverse of its create (design §5.3): its
// topology entry, then, once the topology controller deleted the
// MachineDeployment, its worker class entry, its templates and its machines.
// A machine another pool also applies is released, never deleted.
func (r *nodePoolResource) delete(
	ctx context.Context,
	client *capi.ObjectClient,
	in nodePoolInputs,
	objectName string,
	rec *templateRecord,
) error {
	pool := client.WithFieldManager(nodePoolFieldManager(in.Name))
	catalog, err := client.Catalog(ctx)
	if err != nil {
		return err
	}
	clusterGVK, err := coreKind(catalog, "Cluster")
	if err != nil {
		return err
	}
	templates := poolTemplates(rec)

	cluster, err := client.Get(ctx, clusterGVK, in.Namespace, in.Cluster)
	switch {
	case errors.Is(err, capi.ErrObjectNotFound):
		// The Cluster is gone, and its topology with it.
	case err != nil:
		return fmt.Errorf("reading Cluster %s/%s: %w", in.Namespace, in.Cluster, err)
	default:
		if err := removeTopologyEntry(ctx, client, pool, in, cluster, objectName); err != nil {
			return err
		}
		class, err := poolClassOf(ctx, client, cluster, in.Namespace)
		if err != nil {
			return err
		}
		if class != nil {
			for _, ref := range capi.ClassEntryTemplateRefs(class, in.Spec.Class) {
				templates = appendTemplateRef(templates, ref)
			}
			if err := removeClassEntry(ctx, client, pool, in, class); err != nil {
				return err
			}
		}
	}

	if len(templates) > 0 {
		kept, err := capi.CollectRetiredTemplates(ctx, client, catalog, in.Namespace, templates)
		if err != nil {
			return fmt.Errorf("deleting the pool's templates: %w", err)
		}
		if len(kept) > 0 {
			return fmt.Errorf("the pool's templates are still in use: %v", kept)
		}
	}

	names := make([]string, 0, len(in.Machines))
	for _, m := range in.Machines {
		names = append(names, m.Name)
	}
	return releaseOrDeleteMachines(ctx, client, in.Namespace, nodePoolFieldManager(in.Name), names)
}

// removeTopologyEntry releases the entry from the cluster's manager, applies
// the pool's manager without it (server-side apply removes a list item its
// only manager stops applying) and waits for the MachineDeployment to go.
func removeTopologyEntry(
	ctx context.Context,
	client, pool *capi.ObjectClient,
	in nodePoolInputs,
	cluster *unstructured.Unstructured,
	objectName string,
) error {
	clusterGVK := cluster.GroupVersionKind()
	if findTopologyEntry(cluster, in.Name) != nil {
		if _, err := client.ReleaseEntry(
			ctx, clusterGVK, in.Namespace, in.Cluster,
			capi.DefaultFieldManager, topologyEntryPath(in.Name),
		); err != nil {
			return err
		}
		group := nodeGroupInputs{
			Cluster:     in.Cluster,
			Namespace:   in.Namespace,
			Name:        in.Name,
			CoreVersion: clusterGVK.Version,
		}
		if _, err := pool.Apply(ctx, renderTopologyRemoval(group), false); err != nil {
			return fmt.Errorf("removing topology entry %s: %w", in.Name, err)
		}
	}
	if objectName == "" {
		return nil
	}
	mdGVK := clusterGVK
	mdGVK.Kind = "MachineDeployment"
	timeout := remaining(ctx, 30*time.Minute)
	if err := client.WaitForDeletion(
		ctx, mdGVK, in.Namespace, objectName, capi.WaitOptions{Timeout: timeout},
	); err != nil {
		return fmt.Errorf("waiting for MachineDeployment %s/%s to be deleted: %w",
			in.Namespace, objectName, err)
	}
	return nil
}

// poolClassOf reads the cluster's ClusterClass; nil when it names none or
// it is gone.
func poolClassOf(
	ctx context.Context,
	client *capi.ObjectClient,
	cluster *unstructured.Unstructured,
	namespace string,
) (*unstructured.Unstructured, error) {
	name, classNamespace := clusterClassRef(cluster)
	if name == "" {
		return nil, nil
	}
	if classNamespace == "" {
		classNamespace = namespace
	}
	gvk := cluster.GroupVersionKind()
	gvk.Kind = "ClusterClass"
	class, err := client.Get(ctx, gvk, classNamespace, name)
	if errors.Is(err, capi.ErrObjectNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading ClusterClass %s/%s: %w", classNamespace, name, err)
	}
	return class, nil
}

// removeClassEntry removes the pool's worker class entry as
// removeTopologyEntry removes its topology entry. The last worker class
// leaves the stack's placeholder in its place, in the same apply: the
// ClusterClass webhook refuses the stack's "*" worker patches on a class
// with no worker class.
func removeClassEntry(
	ctx context.Context,
	client, pool *capi.ObjectClient,
	in nodePoolInputs,
	class *unstructured.Unstructured,
) error {
	className := in.Spec.Class
	if !hasClassEntry(class, className) {
		return nil
	}
	entries := []any{}
	if lastWorkerClass(class, className) {
		live, err := readPoolCluster(ctx, client, in.Namespace, in.Cluster)
		if err != nil {
			return err
		}
		placeholder, err := capi.RenderPlaceholderClass(
			ctx,
			live.catalog,
			live.stack,
			live.stackCtx,
		)
		if err != nil {
			return fmt.Errorf("rendering the placeholder worker class: %w", err)
		}
		for i := range placeholder.Templates {
			if _, err := pool.Apply(ctx, &placeholder.Templates[i], false); err != nil {
				return fmt.Errorf("applying %s %s: %w", placeholder.Templates[i].GetKind(),
					placeholder.Templates[i].GetName(), err)
			}
		}
		entries = append(entries, placeholder.Entry)
	}
	gvk := class.GroupVersionKind()
	if _, err := client.ReleaseEntry(
		ctx, gvk, class.GetNamespace(), class.GetName(),
		capi.DefaultFieldManager, classEntryPath(className),
	); err != nil {
		return err
	}
	patch := newObject(gvk, class.GetNamespace(), class.GetName(), nil, nil)
	patch.Object["spec"] = map[string]any{
		"workers": map[string]any{"machineDeployments": entries},
	}
	if _, err := pool.Apply(ctx, patch, false); err != nil {
		return fmt.Errorf("removing worker class %s: %w", className, err)
	}
	return nil
}

// lastWorkerClass reports that className is class's only worker class.
func lastWorkerClass(class *unstructured.Unstructured, className string) bool {
	mds, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	for _, md := range mds {
		if m, ok := md.(map[string]any); ok && m["class"] != className {
			return false
		}
	}
	return true
}

func hasClassEntry(class *unstructured.Unstructured, className string) bool {
	mds, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	for _, md := range mds {
		if m, ok := md.(map[string]any); ok && m["class"] == className {
			return true
		}
	}
	return false
}

// poolTemplates are the templates the pool's record names, current then
// retired.
func poolTemplates(rec *templateRecord) []capi.RecordedTemplate {
	if rec == nil {
		return nil
	}
	var out []capi.RecordedTemplate
	for _, t := range append(recordedTemplates(rec.Current), rec.Retired...) {
		out = appendTemplate(out, t)
	}
	return out
}

func appendTemplateRef(list []capi.RecordedTemplate, ref map[string]any) []capi.RecordedTemplate {
	apiVersion, _ := ref["apiVersion"].(string)
	kind, _ := ref["kind"].(string)
	name, _ := ref["name"].(string)
	if kind == "" || name == "" {
		return list
	}
	return appendTemplate(
		list,
		capi.RecordedTemplate{APIVersion: apiVersion, Kind: kind, Name: name},
	)
}

func appendTemplate(list []capi.RecordedTemplate, t capi.RecordedTemplate) []capi.RecordedTemplate {
	if t.Kind == "" || t.Name == "" || t.APIVersion == "" {
		return list
	}
	for _, have := range list {
		if have.Kind == t.Kind && have.Name == t.Name {
			return list
		}
	}
	return append(list, t)
}

// releaseOrDeleteMachines deletes each machine's Hardware and BMC Secret,
// unless another of this provider's managers (another pool, the cluster's
// control plane) also applies it: then only manager's fields are released.
func releaseOrDeleteMachines(
	ctx context.Context,
	client *capi.ObjectClient,
	namespace, manager string,
	names []string,
) error {
	var claimed []string
	for _, name := range names {
		// A machine CAPT still runs on keeps its Hardware and BMC Secret:
		// the scale-down frees it, and the next apply removes it.
		if owner := capi.HardwareOwner(
			ctx,
			client,
			hardwareV1alpha2,
			namespace,
			name,
		); owner != "" {
			claimed = append(claimed, fmt.Sprintf("%s (claimed by %s)", name, owner))
			continue
		}
		for _, obj := range []struct {
			gvk  k8sschema.GroupVersionKind
			name string
		}{
			{hardwareV1alpha2, name},
			{secretV1, capi.StackBMCSecretName(name)},
		} {
			shared, err := client.ReleaseIfShared(ctx, obj.gvk, namespace, obj.name, manager)
			if err != nil {
				return fmt.Errorf("releasing %s %s/%s: %w", obj.gvk.Kind, namespace, obj.name, err)
			}
			if shared {
				continue
			}
			if err := client.Delete(ctx, obj.gvk, namespace, obj.name); err != nil {
				return fmt.Errorf("deleting %s %s/%s: %w", obj.gvk.Kind, namespace, obj.name, err)
			}
		}
	}
	if len(claimed) > 0 {
		return fmt.Errorf(
			"machines still in use were not removed: %s. Their Machines must go first (lower replicas, "+
				"and let Cluster API drain them); apply again once they have",
			strings.Join(claimed, ", "),
		)
	}
	return nil
}
