// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The cluster's scoped token (design §7, proofs §4): a ServiceAccount in
// the cluster's namespace bound to a Role over the kinds its pools apply,
// with a token Secret made by hand so the ServiceAccount never lists it and
// the cleaner of legacy tokens never considers it. Outside the namespace
// it reads CRDs only, which the kind catalog discovers kinds from.

// TinkerbellMachineResources are the kinds a Tinkerbell pool's machines
// render in (MachineObjects, inventory.go): Hardware and rufio Machines.
var TinkerbellMachineResources = []schema.GroupVersionResource{
	{
		Group:    schema.FromAPIVersionAndKind(tinkHardwareAPIVersion, tinkHardwareKind).Group,
		Version:  schema.FromAPIVersionAndKind(tinkHardwareAPIVersion, tinkHardwareKind).Version,
		Resource: "hardware",
	},
	{Group: rufioAPIGroup, Version: "v1alpha1", Resource: "machines"},
}

// tokenWait bounds ReadToken's wait for the token controller.
var tokenWait = 2 * time.Minute

// addonsAPIGroup holds CAAPH's HelmChartProxies and HelmReleaseProxies and
// Cluster API's ClusterResourceSets and their bindings.
const addonsAPIGroup = "addons.cluster.x-k8s.io"

var (
	tokenWriteVerbs = []any{"get", "list", "watch", "create", "patch", "update", "delete"}
	tokenReadVerbs  = []any{"get", "list", "watch"}
)

// TokenAccount is the cluster's ServiceAccount, Role and RoleBinding.
func TokenAccount(cluster string) string { return cluster + "-capi" }

// TokenSecretName is the cluster's token Secret.
func TokenSecretName(cluster string) string { return TokenAccount(cluster) + "-token" }

// tokenCRDRead is the cluster-scoped CRD-read ClusterRole and its binding,
// named after the namespace and the cluster so no two clusters share it.
func tokenCRDRead(namespace, cluster string) string {
	return "capi-crd-read-" + namespace + "-" + cluster
}

// TokenObjects are the objects of the token for cluster in namespace, in
// apply order: ServiceAccount, Role, RoleBinding, ClusterRole,
// ClusterRoleBinding, then the token Secret. The Role writes
// stackResources (the templates and machines the cluster's pools apply),
// Clusters, ClusterClasses and Secrets, and reads what a pool watches and
// IP addresses. It also writes the addon kinds a configuration builds from
// the cluster's ref (capi_helm_chart_proxy, capi_cluster_resource_set):
// HelmChartProxies, ClusterResourceSets and the ConfigMaps that hold a
// resource set's manifests, and reads what they wait on, HelmReleaseProxies
// and ClusterResourceSetBindings. Without them every addon of a cluster
// reached through its ref is refused, the first read included.
func TokenObjects(
	namespace, cluster string,
	stackResources []schema.GroupVersionResource,
) []unstructured.Unstructured {
	account := TokenAccount(cluster)
	subject := []any{map[string]any{
		"kind": "ServiceAccount", "name": account, "namespace": namespace,
	}}
	rules := []any{
		tokenRule("cluster.x-k8s.io", tokenWriteVerbs, "clusters", "clusterclasses"),
		tokenRule("cluster.x-k8s.io", tokenReadVerbs,
			"machinedeployments", "machinesets", "machines", "machinehealthchecks"),
	}
	byGroup := map[string][]string{}
	for _, r := range stackResources {
		if !slices.Contains(byGroup[r.Group], r.Resource) {
			byGroup[r.Group] = append(byGroup[r.Group], r.Resource)
		}
	}
	for _, group := range slices.Sorted(maps.Keys(byGroup)) {
		resources := byGroup[group]
		slices.Sort(resources)
		rules = append(rules, tokenRule(group, tokenWriteVerbs, resources...))
	}
	rules = append(
		rules,
		tokenRule("", tokenWriteVerbs, "configmaps", "secrets"),
		tokenRule("ipam.cluster.x-k8s.io", tokenReadVerbs, "ipaddressclaims", "ipaddresses"),
		tokenRule(addonsAPIGroup, tokenWriteVerbs, "clusterresourcesets", "helmchartproxies"),
		tokenRule(
			addonsAPIGroup,
			tokenReadVerbs,
			"clusterresourcesetbindings",
			"helmreleaseproxies",
		),
	)
	crdRead := tokenCRDRead(namespace, cluster)

	sa := unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount",
	}}
	sa.SetName(account)
	sa.SetNamespace(namespace)
	secret := unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/service-account-token",
	}}
	secret.SetName(TokenSecretName(cluster))
	secret.SetNamespace(namespace)
	secret.SetAnnotations(map[string]string{"kubernetes.io/service-account.name": account})
	return []unstructured.Unstructured{
		sa,
		rbacObject("Role", namespace, account, map[string]any{"rules": rules}),
		rbacObject("RoleBinding", namespace, account, map[string]any{
			"roleRef":  roleRef("Role", account),
			"subjects": subject,
		}),
		rbacObject("ClusterRole", "", crdRead, map[string]any{"rules": []any{
			tokenRule("apiextensions.k8s.io", tokenReadVerbs, "customresourcedefinitions"),
		}}),
		rbacObject("ClusterRoleBinding", "", crdRead, map[string]any{
			"roleRef":  roleRef("ClusterRole", crdRead),
			"subjects": subject,
		}),
		secret,
	}
}

// tokenRule is one RBAC rule.
func tokenRule(group string, verbs []any, resources ...string) any {
	return map[string]any{
		"apiGroups": []any{group},
		"resources": stringsToAny(resources),
		"verbs":     verbs,
	}
}

// roleRef refers to the Role or ClusterRole name.
func roleRef(kind, name string) map[string]any {
	return map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": kind, "name": name}
}

// rbacObject is an rbac.authorization.k8s.io/v1 object; namespace "" is a
// cluster-scoped one.
func rbacObject(kind, namespace, name string, body map[string]any) unstructured.Unstructured {
	obj := unstructured.Unstructured{Object: body}
	obj.SetAPIVersion("rbac.authorization.k8s.io/v1")
	obj.SetKind(kind)
	obj.SetName(name)
	if namespace != "" {
		obj.SetNamespace(namespace)
	}
	return obj
}

// ReadToken is the token and CA certificate (PEM) of cluster's token Secret
// in namespace, once the token controller has filled it: it waits at most
// two minutes, and a Secret still empty then is an error naming it.
func ReadToken(
	ctx context.Context,
	client *ObjectClient,
	namespace, cluster string,
) (string, string, error) {
	name := TokenSecretName(cluster)
	deadline := WaitDeadline(ctx, tokenWait)
	secretGVK := schema.GroupVersionKind{Version: "v1", Kind: "Secret"}
	for {
		live, err := client.Get(ctx, secretGVK, namespace, name)
		if err != nil {
			return "", "", fmt.Errorf("reading token Secret %s/%s: %w", namespace, name, err)
		}
		token, _, _ := unstructured.NestedString(live.Object, "data", "token")
		ca, _, _ := unstructured.NestedString(live.Object, "data", "ca.crt")
		if token != "" && ca != "" {
			t, err := base64.StdEncoding.DecodeString(token)
			if err != nil {
				return "", "", fmt.Errorf("token Secret %s/%s: token: %w", namespace, name, err)
			}
			c, err := base64.StdEncoding.DecodeString(ca)
			if err != nil {
				return "", "", fmt.Errorf("token Secret %s/%s: ca.crt: %w", namespace, name, err)
			}
			return string(t), string(c), nil
		}
		if !time.Now().Before(deadline) {
			return "", "", MarkTimedOut(fmt.Errorf(
				"token Secret %s/%s: the token controller has not filled it after %s",
				namespace, name, tokenWait,
			))
		}
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-time.After(PollDelay(2*time.Second, deadline)):
		}
	}
}

// EnsureToken applies the token objects of the cluster sc names on the
// cluster c reaches, its Role over the kinds stack s's pools render (the
// placeholder worker class's templates, and a Tinkerbell stack's machines),
// and returns the token once the token controller has filled it
// (ReadToken). Applied with force: the objects are this provider's.
func (c *ObjectClient) EnsureToken(ctx context.Context, s Stack, sc StackCluster) (string, error) {
	resources, err := c.stackTokenResources(ctx, s, sc)
	if err != nil {
		return "", fmt.Errorf("the token's kinds: %w", err)
	}
	objs := TokenObjects(sc.Namespace, sc.Name, resources)
	for i := range objs {
		if _, err := c.Apply(ctx, &objs[i], true); err != nil {
			return "", fmt.Errorf(
				"applying %s %s: %w",
				objs[i].GetKind(),
				ObjectKey(objs[i].GetNamespace(), objs[i].GetName()),
				err,
			)
		}
	}
	token, _, err := ReadToken(ctx, c, sc.Namespace, sc.Name)
	return token, err
}

// stackTokenResources are the resources stack s renders (stackRenderedKinds),
// resolved on c, and a Tinkerbell stack's machines.
func (c *ObjectClient) stackTokenResources(
	ctx context.Context,
	s Stack,
	sc StackCluster,
) ([]schema.GroupVersionResource, error) {
	kinds, err := c.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	gvks, err := stackRenderedKinds(ctx, kinds, c.cluster, s, sc)
	if err != nil {
		return nil, err
	}
	var out []schema.GroupVersionResource
	for _, gvk := range gvks {
		m, err := c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			return nil, fmt.Errorf("resolving %s: %w", gvk.Kind, err)
		}
		out = append(out, m.Resource)
	}
	if _, ok := s.(TinkerbellTalosStack); ok {
		out = append(out, TinkerbellMachineResources...)
	}
	return out, nil
}

// stackRenderedKinds are the kinds stack s renders for cluster sc beside
// the core Cluster and ClusterClass (which the Role always carries): the
// cluster's templates, the stack's own objects (an install Task, the CNI's
// proxy) and a worker class's templates, each kind once, in render order.
func stackRenderedKinds(
	ctx context.Context,
	kinds *KindCatalog,
	mgmt *Cluster,
	s Stack,
	sc StackCluster,
) ([]schema.GroupVersionKind, error) {
	var objs []unstructured.Unstructured
	opts, err := s.Options(sc, kinds)
	if err != nil {
		return nil, err
	}
	gen, err := NewManifestGenerator(staticKinds{kinds}).Render(ctx, mgmt, opts)
	if err != nil {
		return nil, err
	}
	decoded, err := DecodeDocuments(gen.Manifest)
	if err != nil {
		return nil, err
	}
	for _, o := range decoded {
		objs = append(objs, *o)
	}
	if o, ok := s.(stackObjecter); ok {
		own, err := o.Objects(sc)
		if err != nil {
			return nil, err
		}
		objs = append(objs, own...)
	}
	pc, err := RenderPoolClass(ctx, kinds, s, sc, placeholderPool(), nil, PoolTemplateOverrides{})
	if err != nil {
		return nil, err
	}
	objs = append(objs, pc.Templates...)

	seen := map[schema.GroupKind]bool{
		{Group: clusterAPIGroup, Kind: "Cluster"}:      true,
		{Group: clusterAPIGroup, Kind: "ClusterClass"}: true,
	}
	var out []schema.GroupVersionKind
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		if seen[gvk.GroupKind()] {
			continue
		}
		seen[gvk.GroupKind()] = true
		out = append(out, gvk)
	}
	return out, nil
}
