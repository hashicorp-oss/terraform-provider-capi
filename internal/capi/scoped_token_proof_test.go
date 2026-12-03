// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

const proofPoolAccount = "capi-pool"

var allVerbs = []any{"get", "list", "watch", "create", "patch", "update", "delete"}

func rule(group string, verbs []any, resources ...string) any {
	return map[string]any{
		"apiGroups": []any{group},
		"resources": stringsToAny(resources),
		"verbs":     verbs,
	}
}

func rbacObject(kind, ns, name string, body map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: body}
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group: "rbac.authorization.k8s.io", Version: "v1", Kind: kind,
	})
	obj.SetName(name)
	if ns != "" {
		obj.SetNamespace(ns)
	}
	return obj
}

// poolRole is the namespaced Role spec §7 gives the cluster's token: the kinds
// the stacks render, the machines' Tinkerbell Hardware and rufio Machines, the
// Cluster API objects a pool reads, Secrets, and IP address claims. The CAPD
// proof exercises only the docker/kubeadm and Cluster API rules.
func poolRole(ns string) *unstructured.Unstructured {
	read := []any{"get", "list", "watch"}
	return rbacObject("Role", ns, proofPoolAccount, map[string]any{"rules": []any{
		rule("cluster.x-k8s.io", allVerbs, "clusters", "clusterclasses"),
		rule(
			"cluster.x-k8s.io",
			read,
			"machinedeployments",
			"machinesets",
			"machines",
			"machinehealthchecks",
		),
		rule("infrastructure.cluster.x-k8s.io", allVerbs,
			"dockermachinetemplates", "tinkerbellmachinetemplates"),
		rule(
			schema.FromAPIVersionAndKind(tinkHardwareAPIVersion, tinkHardwareKind).Group,
			allVerbs,
			"hardware",
		),
		rule(rufioAPIGroup, allVerbs, "machines"),
		rule(
			"bootstrap.cluster.x-k8s.io",
			allVerbs,
			"kubeadmconfigtemplates",
			"talosconfigtemplates",
		),
		rule("", allVerbs, "secrets"),
		rule("ipam.cluster.x-k8s.io", read, "ipaddressclaims", "ipaddresses"),
	}})
}

// tokenConfig creates the ServiceAccount, its Role and binding, and a
// long-lived token Secret created by hand, and returns a connection that
// authenticates with that token alone.
func tokenConfig(t *testing.T, admin *ObjectClient, adminCfg *rest.Config, ns string) *rest.Config {
	t.Helper()
	ctx := context.Background()
	sa := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount",
		"metadata": map[string]any{"name": proofPoolAccount, "namespace": ns},
	}}
	binding := rbacObject("RoleBinding", ns, proofPoolAccount, map[string]any{
		"roleRef": map[string]any{
			"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": proofPoolAccount,
		},
		"subjects": []any{map[string]any{
			"kind": "ServiceAccount", "name": proofPoolAccount, "namespace": ns,
		}},
	})
	secret := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/service-account-token",
		"metadata": map[string]any{
			"name": proofPoolAccount + "-token", "namespace": ns,
			"annotations": map[string]any{"kubernetes.io/service-account.name": proofPoolAccount},
		},
	}}
	applyAll(t, admin, []*unstructured.Unstructured{sa, poolRole(ns), binding, secret})
	var token []byte
	waitUntil(
		t,
		time.Minute,
		"the token controller to fill "+secret.GetName(),
		func() (bool, error) {
			live, err := admin.Get(
				ctx,
				schema.GroupVersionKind{Version: "v1", Kind: "Secret"},
				ns,
				secret.GetName(),
			)
			if err != nil {
				return false, err
			}
			encoded, _, _ := unstructured.NestedString(live.Object, "data", "token")
			if encoded == "" {
				return false, nil
			}
			token, err = base64.StdEncoding.DecodeString(encoded)
			return err == nil, err
		},
	)
	return &rest.Config{
		Host:            adminCfg.Host,
		TLSClientConfig: rest.TLSClientConfig{CAData: adminCfg.CAData},
		BearerToken:     string(token),
	}
}

// poolOperation is one call a pool makes, by name.
type poolOperation struct {
	name string
	run  func() error
}

// denials runs every operation and returns the ones the API server refused
// as forbidden, by name; any other failure fails the test.
func denials(t *testing.T, ops []poolOperation) []string {
	t.Helper()
	var denied []string
	for _, op := range ops {
		err := op.run()
		switch {
		case err == nil:
		case apierrors.IsForbidden(err) || strings.Contains(err.Error(), "forbidden"):
			denied = append(denied, op.name)
			t.Logf("denied: %s: %v", op.name, err)
		default:
			t.Fatalf("%s: %v", op.name, err)
		}
	}
	return denied
}

// Proof S4 (docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md
// §11 and §7): a pool's operations through a token bound to a namespaced
// Role, and what that Role lacks.
func TestProof_ScopedTokenRunsAPool(t *testing.T) {
	ctx := context.Background()
	adminCfg := proofAdminConfig(t)
	admin := proofClient(t, adminCfg, "proof/cluster")
	ns := proofNamespace(t, admin)
	opts := proofDockerClass(ns, nil) // no worker patch: the only pool comes and goes

	// The CRD-read ClusterRole step 2 adds. Cluster scoped and named after the
	// namespace, which every run reuses: a copy a failed run left behind would
	// grant the CRD list before step 1, so it goes first (RBAC has the setup
	// below to catch up), and cleanup removes it however the test ends.
	crdRead := "capi-pool-crd-read-" + ns
	crdRole := rbacObject("ClusterRole", "", crdRead, map[string]any{"rules": []any{
		rule("apiextensions.k8s.io", []any{"get", "list", "watch"}, "customresourcedefinitions"),
	}})
	crdBinding := rbacObject("ClusterRoleBinding", "", crdRead, map[string]any{
		"roleRef": map[string]any{
			"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": crdRead,
		},
		"subjects": []any{map[string]any{
			"kind": "ServiceAccount", "name": proofPoolAccount, "namespace": ns,
		}},
	})
	deleteCRDRead := func() error {
		for _, o := range []*unstructured.Unstructured{crdBinding, crdRole} {
			if err := admin.Delete(
				context.Background(),
				o.GroupVersionKind(),
				"",
				crdRead,
			); err != nil {
				return fmt.Errorf("deleting %s %s: %w", o.GetKind(), crdRead, err)
			}
		}
		return nil
	}
	if err := deleteCRDRead(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := deleteCRDRead(); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	applyAll(t, admin, proofRender(t, opts))
	waitUntil(t, 10*time.Minute, "the workload kubeconfig Secret", func() (bool, error) {
		_, err := admin.Get(
			ctx,
			schema.GroupVersionKind{Version: "v1", Kind: "Secret"},
			ns,
			"proof-kubeconfig",
		)
		return err == nil, err
	})

	cfg := tokenConfig(t, admin, adminCfg, ns)
	entry, templates := poolObjects(t, opts, "md-t")
	classGVK := proofGVK(t, admin, "ClusterClass")
	clusterGVK := proofGVK(t, admin, "Cluster")
	operations := func(c *ObjectClient) []poolOperation {
		apply := func(o *unstructured.Unstructured) func() error {
			return func() error { _, err := c.Apply(ctx, o, false); return err }
		}
		return []poolOperation{
			{"list CRDs (the kind catalog)", func() error { _, err := c.Catalog(ctx); return err }},
			{"apply the worker templates", func() error {
				for _, tmpl := range templates {
					if err := apply(tmpl)(); err != nil {
						return err
					}
				}
				return nil
			}},
			{"apply the worker class entry", apply(classEntryApply(classGVK, ns, "proof", entry))},
			{
				"apply the topology entry",
				apply(topologyEntry(clusterGVK, ns, "proof", "md-t", "md-t", 0, nil)),
			},
			{"list MachineDeployments", func() error {
				_, err := c.List(ctx, proofGVK(t, admin, "MachineDeployment"), ns, "")
				return err
			}},
			{"get the workload kubeconfig Secret", func() error {
				_, err := c.Get(
					ctx,
					schema.GroupVersionKind{Version: "v1", Kind: "Secret"},
					ns,
					"proof-kubeconfig",
				)
				return err
			}},
		}
	}

	// 1. The namespaced Role alone: everything but the kind catalog's CRD list.
	denied := denials(t, operations(proofClient(t, cfg, "proof/pool/md-t")))
	if !slices.Equal(denied, []string{"list CRDs (the kind catalog)"}) {
		t.Fatalf(
			"denied with the namespaced Role alone: %v, want [list CRDs (the kind catalog)]",
			denied,
		)
	}

	// 2. The kind catalog lists CRDs, which are cluster scoped.
	applyAll(t, admin, []*unstructured.Unstructured{crdRole, crdBinding})

	// 3. With the final rules a whole pool lifecycle runs through the token.
	DefaultClientCache.Invalidate(&Cluster{Name: "capi-proof", RESTConfig: cfg})
	token := proofClient(t, cfg, "proof/pool/md-t")
	if again := denials(t, operations(token)); len(again) > 0 {
		t.Fatalf("still denied with the final rules: %v", again)
	}
	removePool(t, token, opts, ns, "proof", "md-t") // releases what step 3's operations applied
	addPool(t, token, opts, ns, "proof", "md-t")
	removePool(t, token, opts, ns, "proof", "md-t")

	// 4. The token Secret is not one the ServiceAccount lists: the legacy
	// token cleaner only considers secrets a ServiceAccount references.
	sa, err := admin.Get(
		ctx,
		schema.GroupVersionKind{Version: "v1", Kind: "ServiceAccount"},
		ns,
		proofPoolAccount,
	)
	if err != nil {
		t.Fatal(err)
	}
	refs, _, _ := unstructured.NestedSlice(sa.Object, "secrets")
	for _, r := range refs {
		if ref, _ := r.(map[string]any); ref["name"] == proofPoolAccount+"-token" {
			t.Errorf("the ServiceAccount lists its token Secret: %v", refs)
		}
	}
}

// roleGrants reports whether role grants verb on group/resource.
func roleGrants(role *unstructured.Unstructured, group, resource, verb string) bool {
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

// The pool Role covers the API groups the inventory renders machines in:
// Tinkerbell Hardware and rufio Machines (inventory.go), not Cluster API's
// infrastructure group.
func TestPoolRole_CoversTheInventoryKinds(t *testing.T) {
	role := poolRole("ns")
	hardware := schema.FromAPIVersionAndKind(tinkHardwareAPIVersion, tinkHardwareKind).Group
	for _, want := range []struct{ group, resource string }{
		{hardware, "hardware"},
		{rufioAPIGroup, "machines"},
	} {
		for _, verb := range []string{"get", "create", "patch", "delete"} {
			if !roleGrants(role, want.group, want.resource, verb) {
				t.Errorf(
					"the pool Role does not grant %s on %s/%s",
					verb,
					want.group,
					want.resource,
				)
			}
		}
	}
	if roleGrants(role, "infrastructure.cluster.x-k8s.io", "hardware", "get") {
		t.Error(
			"the pool Role grants hardware in infrastructure.cluster.x-k8s.io, where no Hardware lives",
		)
	}
}
