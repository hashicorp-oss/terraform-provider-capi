// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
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
// the stacks render, the Cluster API objects a pool reads, Secrets, and IP
// address claims.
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
			"dockermachinetemplates", "tinkerbellmachinetemplates", "hardware"),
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

	// 1. The namespaced Role alone.
	denied := denials(t, operations(proofClient(t, cfg, "proof/pool/md-t")))
	t.Logf("denied with the namespaced Role alone: %v", denied)

	// 2. The kind catalog lists CRDs, which are cluster scoped.
	if slices.Contains(denied, "list CRDs (the kind catalog)") {
		name := "capi-pool-crd-read-" + ns
		role := rbacObject("ClusterRole", "", name, map[string]any{"rules": []any{
			rule(
				"apiextensions.k8s.io",
				[]any{"get", "list", "watch"},
				"customresourcedefinitions",
			),
		}})
		binding := rbacObject("ClusterRoleBinding", "", name, map[string]any{
			"roleRef": map[string]any{
				"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": name,
			},
			"subjects": []any{map[string]any{
				"kind": "ServiceAccount", "name": proofPoolAccount, "namespace": ns,
			}},
		})
		applyAll(t, admin, []*unstructured.Unstructured{role, binding})
		t.Cleanup(func() {
			for _, o := range []*unstructured.Unstructured{binding, role} {
				if err := admin.Delete(
					context.Background(),
					o.GroupVersionKind(),
					"",
					o.GetName(),
				); err != nil {
					t.Errorf("cleanup: deleting %s %s: %v", o.GetKind(), name, err)
				}
			}
		})
	}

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
	if slices.Contains(denied, "list CRDs (the kind catalog)") {
		t.Log("final rules: the namespaced Role plus the CRD-read ClusterRole")
	} else {
		t.Log("final rules: the namespaced Role alone")
	}
}
