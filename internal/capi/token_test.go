// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// talosTokenResources are the kinds a talos pool applies: its worker
// templates and its machines.
func talosTokenResources() []schema.GroupVersionResource {
	return append([]schema.GroupVersionResource{
		{
			Group:    "infrastructure.cluster.x-k8s.io",
			Version:  "v1beta2",
			Resource: "tinkerbellmachinetemplates",
		},
		{Group: "bootstrap.cluster.x-k8s.io", Version: "v1beta1", Resource: "talosconfigtemplates"},
	}, TinkerbellMachineResources...)
}

// tokenObject is the object of kind in objs; it fails unless there is one.
func tokenObject(
	t *testing.T,
	objs []unstructured.Unstructured,
	kind string,
) unstructured.Unstructured {
	t.Helper()
	var found []unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() == kind {
			found = append(found, o)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d %s objects, want 1", len(found), kind)
	}
	return found[0]
}

// roleGrants reports whether role grants verb on group/resource.
func roleGrants(role unstructured.Unstructured, group, resource, verb string) bool {
	rules, _, _ := unstructured.NestedSlice(role.Object, "rules")
	for _, r := range rules {
		rule, _ := r.(map[string]any)
		groups, _, _ := unstructured.NestedStringSlice(rule, "apiGroups")
		resources, _, _ := unstructured.NestedStringSlice(rule, "resources")
		verbs, _, _ := unstructured.NestedStringSlice(rule, "verbs")
		if slices.Contains(groups, group) && slices.Contains(resources, resource) &&
			slices.Contains(verbs, verb) {
			return true
		}
	}
	return false
}

// Review Focus 4: two clusters in one namespace share no object name.
func TestTokenObjects_NamesAreClusterScoped(t *testing.T) {
	names := func(cluster string) map[string]bool {
		out := map[string]bool{}
		for _, o := range TokenObjects("tinkerbell", cluster, talosTokenResources()) {
			out[o.GetKind()+" "+o.GetNamespace()+"/"+o.GetName()] = true
		}
		return out
	}
	a, b := names("talos"), names("edge")
	if len(a) != 6 {
		t.Errorf(
			"objects = %v, want ServiceAccount, Secret, Role, RoleBinding, ClusterRole, ClusterRoleBinding",
			a,
		)
	}
	for name := range a {
		if b[name] {
			t.Errorf("clusters talos and edge both render %s", name)
		}
	}
	objs := TokenObjects("tinkerbell", "talos", nil)
	for kind, want := range map[string]string{
		"ServiceAccount":     "talos-capi",
		"Secret":             "talos-capi-token",
		"Role":               "talos-capi",
		"RoleBinding":        "talos-capi",
		"ClusterRole":        "capi-crd-read-tinkerbell-talos",
		"ClusterRoleBinding": "capi-crd-read-tinkerbell-talos",
	} {
		o := tokenObject(t, objs, kind)
		if got := o.GetName(); got != want {
			t.Errorf("%s = %s, want %s", kind, got, want)
		}
	}
}

// The token Secret is made by hand, so the cleaner of legacy tokens never
// considers it (proofs §4): the ServiceAccount does not list it.
func TestTokenObjects_SecretIsNotListed(t *testing.T) {
	objs := TokenObjects("tinkerbell", "talos", nil)
	secret := tokenObject(t, objs, "Secret")
	if typ, _, _ := unstructured.NestedString(
		secret.Object,
		"type",
	); typ != "kubernetes.io/service-account-token" {
		t.Errorf("type = %q", typ)
	}
	if got := secret.GetAnnotations()["kubernetes.io/service-account.name"]; got != "talos-capi" {
		t.Errorf("service-account.name = %q, want talos-capi", got)
	}
	sa := tokenObject(t, objs, "ServiceAccount")
	if _, ok := sa.Object["secrets"]; ok {
		t.Errorf("the ServiceAccount lists secrets: %v", sa.Object["secrets"])
	}
	binding := tokenObject(t, objs, "ClusterRoleBinding")
	subjects, _, _ := unstructured.NestedSlice(binding.Object, "subjects")
	if len(subjects) != 1 {
		t.Fatalf("subjects = %v", subjects)
	}
	if s, _ := subjects[0].(map[string]any); s["name"] != "talos-capi" ||
		s["namespace"] != "tinkerbell" {
		t.Errorf("the CRD-read binding names %v", s)
	}
}

func TestTokenObjects_RoleCoversTheStackKinds(t *testing.T) {
	objs := TokenObjects("tinkerbell", "talos", talosTokenResources())
	role := tokenObject(t, objs, "Role")
	if role.GetNamespace() != "tinkerbell" {
		t.Errorf("the Role is in %q", role.GetNamespace())
	}
	write := []string{"get", "list", "watch", "create", "patch", "update", "delete"}
	for _, want := range []struct {
		group, resource string
		verbs           []string
	}{
		{"tinkerbell.org", "hardware", write},
		{"bmc.tinkerbell.org", "machines", write},
		{"infrastructure.cluster.x-k8s.io", "tinkerbellmachinetemplates", write},
		{"bootstrap.cluster.x-k8s.io", "talosconfigtemplates", write},
		{"cluster.x-k8s.io", "clusters", write},
		{"cluster.x-k8s.io", "clusterclasses", write},
		{"", "secrets", write},
		{"cluster.x-k8s.io", "machinedeployments", []string{"get", "list", "watch"}},
		{"cluster.x-k8s.io", "machinehealthchecks", []string{"get", "list", "watch"}},
		{"ipam.cluster.x-k8s.io", "ipaddressclaims", []string{"get", "list", "watch"}},
		{"ipam.cluster.x-k8s.io", "ipaddresses", []string{"get", "list", "watch"}},
		{"", "configmaps", write},
		{"addons.cluster.x-k8s.io", "helmchartproxies", write},
		{"addons.cluster.x-k8s.io", "clusterresourcesets", write},
		{"addons.cluster.x-k8s.io", "helmreleaseproxies", []string{"get", "list", "watch"}},
		{"addons.cluster.x-k8s.io", "clusterresourcesetbindings", []string{"get", "list", "watch"}},
	} {
		for _, verb := range want.verbs {
			if !roleGrants(role, want.group, want.resource, verb) {
				t.Errorf("the Role does not grant %s on %s/%s", verb, want.group, want.resource)
			}
		}
	}
	if roleGrants(role, "addons.cluster.x-k8s.io", "helmreleaseproxies", "create") {
		t.Error("the Role writes HelmReleaseProxies; CAAPH owns them")
	}
	if roleGrants(role, "ipam.cluster.x-k8s.io", "ipaddressclaims", "create") {
		t.Error("the Role writes IP address claims; pools only read them")
	}
	if roleGrants(role, "infrastructure.cluster.x-k8s.io", "dockermachinetemplates", "get") {
		t.Error("the Role grants a kind the talos stack does not render")
	}
	crd := tokenObject(t, objs, "ClusterRole")
	if !roleGrants(crd, "apiextensions.k8s.io", "customresourcedefinitions", "list") ||
		roleGrants(crd, "apiextensions.k8s.io", "customresourcedefinitions", "create") {
		t.Errorf("the ClusterRole is not CRD read-only: %v", crd.Object["rules"])
	}
}

// tokenSecret is the cluster's token Secret, filled when token is set.
func tokenSecret(token string) *unstructured.Unstructured {
	s := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/service-account-token",
		"metadata": map[string]any{"name": "talos-capi-token", "namespace": "tinkerbell"},
	}}
	if token != "" {
		s.Object["data"] = map[string]any{
			"token":  base64.StdEncoding.EncodeToString([]byte(token)),
			"ca.crt": base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE-----\n")),
		}
	}
	return s
}

func TestReadToken_ReturnsTheFilledSecret(t *testing.T) {
	client, _ := newFakeObjectClient(t, tokenSecret("abc"))
	token, ca, err := ReadToken(context.Background(), client, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	if token != "abc" || !strings.HasPrefix(ca, "-----BEGIN CERTIFICATE-----") {
		t.Errorf("token, ca = %q, %q", token, ca)
	}
}

// A Secret the token controller never fills ends the wait with an error
// naming it.
func TestReadToken_UnfilledSecretTimesOut(t *testing.T) {
	prev := tokenWait
	tokenWait = 50 * time.Millisecond
	t.Cleanup(func() { tokenWait = prev })
	client, _ := newFakeObjectClient(t, tokenSecret(""))
	_, _, err := ReadToken(context.Background(), client, "tinkerbell", "talos")
	if err == nil || !strings.Contains(err.Error(), "tinkerbell/talos-capi-token") {
		t.Errorf("err = %v, want one naming tinkerbell/talos-capi-token", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the caller's context expired instead: %v", err)
	}
}

// tokenClusterClient is a fake cluster serving the token's kinds, the
// templates of stack s's placeholder worker class, and the filled talos
// token Secret, with kinds resolved from catalog.
func tokenClusterClient(
	t *testing.T,
	catalog *KindCatalog,
	s Stack,
	sc StackCluster,
) (*ObjectClient, *[]string) {
	t.Helper()
	rendered, err := stackRenderedKinds(
		context.Background(),
		catalog,
		&Cluster{Name: "talos"},
		s,
		sc,
	)
	if err != nil {
		t.Fatal(err)
	}
	gvks := []schema.GroupVersionKind{
		{Version: "v1", Kind: "ServiceAccount"},
		{Version: "v1", Kind: "Secret"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "Role"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "RoleBinding"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"},
	}
	gvks = append(gvks, rendered...)
	var versions []schema.GroupVersion
	for _, g := range gvks {
		versions = append(versions, g.GroupVersion())
	}
	mapper := meta.NewDefaultRESTMapper(versions)
	listKinds := map[schema.GroupVersionResource]string{}
	for _, g := range gvks {
		plural := strings.ToLower(g.Kind) + "s"
		gvr := g.GroupVersion().WithResource(plural)
		mapper.AddSpecific(g, gvr, g.GroupVersion().WithResource(strings.ToLower(g.Kind)),
			meta.RESTScopeNamespace)
		listKinds[gvr] = g.Kind + "List"
	}
	fake := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(), listKinds, tokenSecret("tok-123"),
	)
	var applied []string
	fake.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa, ok := action.(k8stesting.PatchAction)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
			return false, nil, nil
		}
		var obj unstructured.Unstructured
		if err := json.Unmarshal(pa.GetPatch(), &obj.Object); err != nil {
			return true, nil, err
		}
		applied = append(applied, obj.GetKind())
		if existing, err := fake.Tracker().
			Get(pa.GetResource(), pa.GetNamespace(), pa.GetName()); err == nil {
			return true, existing, nil // the token controller's data stays
		}
		return true, &obj, fake.Tracker().Create(pa.GetResource(), &obj, pa.GetNamespace())
	})
	client := NewObjectClientFor(&Cluster{Name: "talos"}, fake, mapper, nil, DefaultFieldManager).
		WithKindResolver(staticKinds{catalog})
	return client, &applied
}

// tokenTalosStack is a complete tinkerbell_talos stack: its install Task
// needs the actions.
func tokenTalosStack() TinkerbellTalosStack {
	s := talosStack()
	s.Actions = TinkerbellActions{Repository: "ghcr.io/example/actions", Tag: "v1.0.0"}
	return s
}

// The Role writes every kind the stack renders (design §7): the cluster's
// own templates and objects as well as its pools', so a cluster managed
// through another cluster's ref can apply its stack with that token.
func TestEnsureToken_RoleCoversTheClusterTemplates(t *testing.T) {
	ctx := context.Background()
	sc := StackCluster{Name: "talos", Namespace: "tinkerbell", KubernetesVersion: "v1.37.0"}
	client, _ := tokenClusterClient(t, talosLiveCatalog(t), tokenTalosStack(), sc)
	if _, err := client.EnsureToken(ctx, tokenTalosStack(), sc); err != nil {
		t.Fatal(err)
	}
	role, err := client.Get(ctx,
		schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "Role"},
		"tinkerbell", "talos-capi")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ group, resource string }{
		{"infrastructure.cluster.x-k8s.io", "tinkerbellclustertemplates"},
		{"controlplane.cluster.x-k8s.io", "taloscontrolplanetemplates"},
	} {
		if !roleGrants(*role, want.group, want.resource, "create") {
			t.Errorf("the Role does not write %s/%s", want.group, want.resource)
		}
	}
}

func TestEnsureToken_RoleCoversThePoolTemplates(t *testing.T) {
	ctx := context.Background()
	sc := StackCluster{Name: "talos", Namespace: "tinkerbell", KubernetesVersion: "v1.37.0"}
	client, applied := tokenClusterClient(t, talosLiveCatalog(t), tokenTalosStack(), sc)
	token, err := client.EnsureToken(ctx, tokenTalosStack(), sc)
	if err != nil {
		t.Fatal(err)
	}
	if token != "tok-123" {
		t.Errorf("token = %q, want tok-123", token)
	}
	if want := []string{
		"ServiceAccount", "Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding", "Secret",
	}; !slices.Equal(*applied, want) {
		t.Errorf("applied %v, want %v", *applied, want)
	}
	role, err := client.Get(ctx,
		schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "Role"},
		"tinkerbell", "talos-capi")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ group, resource string }{
		{"infrastructure.cluster.x-k8s.io", "tinkerbellmachinetemplates"},
		{"bootstrap.cluster.x-k8s.io", "talosconfigtemplates"},
		{"tinkerbell.org", "hardware"},
		{"bmc.tinkerbell.org", "machines"},
	} {
		if !roleGrants(*role, want.group, want.resource, "create") {
			t.Errorf("the Role does not write %s/%s", want.group, want.resource)
		}
	}
}
