// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// poolObjects renders opts with only this worker class and returns its
// spec.workers.machineDeployments entry and the two templates it names.
func poolObjects(
	t *testing.T,
	opts GenerateOptions,
	class string,
) (map[string]any, []*unstructured.Unstructured) {
	t.Helper()
	only := *opts.Class // a copy: the caller's ClassSpec keeps its workers
	only.Workers = map[string]WorkerClassSpec{class: proofWorkerClass()}
	opts.Class = &only
	objs := proofRender(t, opts)
	byName := map[string]*unstructured.Unstructured{}
	for _, o := range objs {
		byName[o.GetKind()+"/"+o.GetName()] = o
	}
	for _, cc := range objectsOfKind(objs, "ClusterClass") {
		for _, e := range workerEntries(cc) {
			if e["class"] != class {
				continue
			}
			var templates []*unstructured.Unstructured
			for _, role := range []string{"bootstrap", "infrastructure"} {
				kind, _, _ := unstructured.NestedString(e, role, "templateRef", "kind")
				name, _, _ := unstructured.NestedString(e, role, "templateRef", "name")
				tmpl, ok := byName[kind+"/"+name]
				if !ok {
					t.Fatalf(
						"worker class %s: %s template %s/%s not rendered",
						class,
						role,
						kind,
						name,
					)
				}
				templates = append(templates, tmpl)
			}
			return e, templates
		}
	}
	t.Fatalf("worker class %s not rendered", class)
	return nil, nil
}

// classEntryApply is a ClusterClass apply carrying only the given worker
// class entries; none releases the entry the applying manager owned.
func classEntryApply(
	classGVK schema.GroupVersionKind,
	ns, name string,
	entries ...map[string]any,
) *unstructured.Unstructured {
	list := make([]any, 0, len(entries))
	for _, e := range entries {
		list = append(list, e)
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name, "namespace": ns},
		"spec":     map[string]any{"workers": map[string]any{"machineDeployments": list}},
	}}
	obj.SetGroupVersionKind(classGVK)
	return obj
}

// addPool creates a pool the way capi_node_pool will: its templates, its
// worker class entry, then its topology entry, each under c's manager; it
// waits for the MachineDeployment.
func addPool(t *testing.T, c *ObjectClient, opts GenerateOptions, ns, cluster, class string) {
	t.Helper()
	entry, templates := poolObjects(t, opts, class)
	applyAll(t, c, templates)
	applyAll(t, c, []*unstructured.Unstructured{
		classEntryApply(proofGVK(t, c, "ClusterClass"), ns, cluster, entry),
	})
	applyAll(t, c, []*unstructured.Unstructured{
		topologyEntry(proofGVK(t, c, "Cluster"), ns, cluster, class, class, 0, nil),
	})
	waitUntil(t, 10*time.Minute, class+"'s MachineDeployment", func() (bool, error) {
		return machineDeployment(t, c, ns, class) != nil, nil
	})
}

// removePool deletes a pool in the order the ClusterClass webhook allows:
// its topology entry, then (once the MachineDeployment is gone) its worker
// class entry, then its templates.
func removePool(t *testing.T, c *ObjectClient, opts GenerateOptions, ns, cluster, class string) {
	t.Helper()
	ctx := context.Background()
	applyAll(
		t,
		c,
		[]*unstructured.Unstructured{topologyApply(proofGVK(t, c, "Cluster"), ns, cluster)},
	)
	waitUntil(t, 5*time.Minute, class+"'s MachineDeployment to go", func() (bool, error) {
		return machineDeployment(t, c, ns, class) == nil, nil
	})
	applyAll(t, c, []*unstructured.Unstructured{
		classEntryApply(proofGVK(t, c, "ClusterClass"), ns, cluster),
	})
	_, templates := poolObjects(t, opts, class)
	for _, tmpl := range templates {
		if err := c.Delete(ctx, tmpl.GroupVersionKind(), ns, tmpl.GetName()); err != nil {
			t.Fatalf("deleting %s %s: %v", tmpl.GetKind(), tmpl.GetName(), err)
		}
	}
}

// workerClasses are the worker class names of the ClusterClass "proof", sorted.
func workerClasses(t *testing.T, c *ObjectClient, ns string) []string {
	t.Helper()
	cc, err := c.Get(context.Background(), proofGVK(t, c, "ClusterClass"), ns, "proof")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range workerEntries(cc) {
		class, _ := e["class"].(string)
		out = append(out, class)
	}
	slices.Sort(out)
	return out
}

// entryOwners are the field managers that own the worker class entry class.
func entryOwners(t *testing.T, c *ObjectClient, ns, name, class string) []string {
	t.Helper()
	cc, err := c.Get(context.Background(), proofGVK(t, c, "ClusterClass"), ns, name)
	if err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf(`k:{"class":%q}`, class)
	var owners []string
	for _, mf := range cc.GetManagedFields() {
		if mf.FieldsV1 == nil {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal(mf.FieldsV1.GetRawBytes(), &fields); err != nil {
			t.Fatal(err)
		}
		mds, _, _ := unstructured.NestedMap(fields, "f:spec", "f:workers", "f:machineDeployments")
		if _, ok := mds[key]; ok {
			owners = append(owners, mf.Manager)
		}
	}
	slices.Sort(owners)
	return owners
}

func clusterConditionTrue(t *testing.T, c *ObjectClient, ns, name, condition string) (bool, error) {
	t.Helper()
	cl, err := c.Get(context.Background(), proofGVK(t, c, "Cluster"), ns, name)
	if err != nil {
		return false, err
	}
	conditions, _, _ := unstructured.NestedSlice(cl.Object, "status", "conditions")
	for _, raw := range conditions {
		cond, _ := raw.(map[string]any)
		if cond["type"] == condition {
			return cond["status"] == "True", fmt.Errorf(
				"%s: %v %v",
				condition,
				cond["reason"],
				cond["message"],
			)
		}
	}
	return false, fmt.Errorf("no %s condition yet", condition)
}

// applyRefused applies obj and expects the API server to refuse it with a
// message containing want; it retries for a minute while the refusal is a
// connection error (a webhook restarting). It returns the refusal.
func applyRefused(
	t *testing.T,
	c *ObjectClient,
	obj *unstructured.Unstructured,
	want string,
) error {
	t.Helper()
	var err error
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Second) {
		_, err = c.Apply(context.Background(), obj, false)
		if err == nil || strings.Contains(err.Error(), "denied the request") ||
			time.Now().After(deadline) {
			break
		}
	}
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf(
			"applying %s %s: err = %v, want a refusal containing %q",
			obj.GetKind(),
			obj.GetName(),
			err,
			want,
		)
	}
	return err
}

// noMatchingWorkerClass is the ClusterClass webhook's refusal of a worker
// patch selector that matches no worker class (validateSelectors).
const noMatchingWorkerClass = "matches neither the bootstrap ref nor the infrastructure ref"

// Proof S2 (docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md
// §11 and §5.3): pools own their entries of a shared ClusterClass and of the
// Cluster's topology, each under its own field manager, and capi_cluster's
// applies leave them in place. A worker patch selecting "*" needs at least
// one worker class: (a) and (g) record where the webhook refuses it; (f2) and
// (h) show a placeholder worker class answers it without rolling a pool.
func TestProof_PoolsShareTheClusterClass(t *testing.T) {
	cluster := proofClient(t, proofAdminConfig(t), "proof/cluster")
	pool := func(class string) *ObjectClient { return cluster.WithFieldManager("proof/pool/" + class) }
	ns := proofNamespace(t, cluster)
	classGVK := proofGVK(t, cluster, "ClusterClass")
	bare := proofDockerClass(ns, nil)           // no worker class, no worker patch
	opts := proofDockerClass(ns, []string{"*"}) // no worker class, the "*" worker patch

	// (a) A cluster created before its first pool, with its "*" worker
	// patch: the webhook refuses the ClusterClass.
	objs := proofRender(t, opts)
	var templates []*unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() != "ClusterClass" && o.GetKind() != "Cluster" {
			templates = append(templates, o)
		}
	}
	applyAll(t, cluster, templates)
	err := applyRefused(t, cluster, objectsOfKind(objs, "ClusterClass")[0], noMatchingWorkerClass)
	t.Logf("(a) refusal: %v", err)
	// Without the worker patch the same cluster is accepted.
	applyAll(t, cluster, proofRender(t, bare))
	waitUntil(
		t,
		10*time.Minute,
		"TopologyReconciled on a class without workers",
		func() (bool, error) {
			return clusterConditionTrue(t, cluster, ns, "proof", "TopologyReconciled")
		},
	)

	// (b) Two pools, each under its own manager.
	addPool(t, pool("md-a"), opts, ns, "proof", "md-a")
	addPool(t, pool("md-b"), opts, ns, "proof", "md-b")

	// (c) capi_cluster's apply (no workers, now with the "*" patch) leaves
	// both entries.
	applyAll(t, cluster, proofRender(t, opts))
	if got := workerClasses(t, cluster, ns); !slices.Equal(got, []string{"md-a", "md-b"}) {
		t.Fatalf("after the cluster's apply, worker classes = %v, want [md-a md-b]", got)
	}

	// (d) Removing a worker class still in use is refused by the webhook.
	err = applyRefused(t, pool("md-b"), classEntryApply(classGVK, ns, "proof"), "md-b")
	t.Logf("(d) refusal: %v", err)

	// (e) The right order removes md-b and leaves md-a.
	removePool(t, pool("md-b"), opts, ns, "proof", "md-b")
	if got := workerClasses(t, cluster, ns); !slices.Equal(got, []string{"md-a"}) {
		t.Fatalf("after removing md-b, worker classes = %v, want [md-a]", got)
	}
	if machineDeployment(t, cluster, ns, "md-a") == nil {
		t.Fatal("md-a's MachineDeployment went with md-b")
	}

	// (f) Hand-over (the v6 → v7 migration): the cluster owns md-c's entry,
	// the pool applies the same entry, the cluster lets go.
	withC := proofDockerClass(ns, []string{"*"}, "md-c")
	applyAll(t, cluster, proofRender(t, withC))
	entry, _ := poolObjects(t, withC, "md-c")
	if _, err := pool("md-c").Apply(context.Background(),
		classEntryApply(classGVK, ns, "proof", entry), false); err != nil {
		t.Fatalf("the pool taking md-c's entry over: %v", err)
	}
	applyAll(t, cluster, proofRender(t, opts))
	if got := workerClasses(t, cluster, ns); !slices.Equal(got, []string{"md-a", "md-c"}) {
		t.Fatalf("after the hand-over, worker classes = %v, want [md-a md-c]", got)
	}
	if got := entryOwners(
		t,
		cluster,
		ns,
		"proof",
		"md-c",
	); !slices.Equal(
		got,
		[]string{"proof/pool/md-c"},
	) {
		t.Fatalf("md-c's entry is owned by %v, want [proof/pool/md-c]", got)
	}

	// (f2) The placeholder (design §5.2) added while md-a runs changes the
	// ClusterClass but no template md-a uses: md-a gets no new template and
	// no new MachineSet. The placeholder then goes again, for (g).
	var before rollState
	waitUntil(t, 10*time.Minute, "md-a settled on the patched template", func() (bool, error) {
		s, err := readRollState(t, cluster, ns, "md-a")
		if err != nil {
			return false, err
		}
		if !slices.Equal(s.PreCommands, []string{"echo proof"}) || len(s.MachineSets) == 0 ||
			!mdObserved(t, cluster, ns, "md-a") {
			return false, fmt.Errorf("md-a not settled: %+v", s)
		}
		before = s
		return true, nil
	})
	applyAll(t, cluster, proofRender(t, proofDockerClass(ns, []string{"*"}, "placeholder")))
	waitUntil(
		t,
		3*time.Minute,
		"the ClusterClass with the placeholder to be reconciled",
		func() (bool, error) {
			cc, err := cluster.Get(context.Background(), classGVK, ns, "proof")
			if err != nil {
				return false, err
			}
			observed, _, _ := unstructured.NestedInt64(cc.Object, "status", "observedGeneration")
			return observed == cc.GetGeneration(), nil
		},
	)
	time.Sleep(90 * time.Second) // the topology controller's resync
	after, err := readRollState(t, cluster, ns, "md-a")
	if err != nil {
		t.Fatal(err)
	}
	newSets := slices.DeleteFunc(slices.Clone(after.MachineSets), func(ms string) bool {
		return slices.Contains(before.MachineSets, ms)
	})
	if after.Infrastructure != before.Infrastructure || after.Bootstrap != before.Bootstrap ||
		after.ControlPlaneMachine != before.ControlPlaneMachine || len(newSets) > 0 {
		t.Fatalf("(f2) the placeholder rolled something:\nbefore %+v\nafter  %+v", before, after)
	}
	t.Logf("(f2) md-a unchanged with the placeholder: %+v", after)
	applyAll(t, cluster, proofRender(t, opts))
	if got := workerClasses(t, cluster, ns); !slices.Equal(got, []string{"md-a", "md-c"}) {
		t.Fatalf("after the placeholder went, worker classes = %v, want [md-a md-c]", got)
	}

	// (g) The last pool: md-c (no topology entry) lets its class entry go;
	// md-a's topology entry goes, but its worker class entry is refused
	// while the "*" worker patch remains.
	applyAll(t, pool("md-c"), []*unstructured.Unstructured{classEntryApply(classGVK, ns, "proof")})
	applyAll(t, pool("md-a"), []*unstructured.Unstructured{
		topologyApply(proofGVK(t, cluster, "Cluster"), ns, "proof"),
	})
	waitUntil(t, 5*time.Minute, "md-a's MachineDeployment to go", func() (bool, error) {
		return machineDeployment(t, cluster, ns, "md-a") == nil, nil
	})
	err = applyRefused(
		t,
		pool("md-a"),
		classEntryApply(classGVK, ns, "proof"),
		noMatchingWorkerClass,
	)
	t.Logf("(g) refusal: %v", err)

	// (h) A worker class the cluster always renders and no topology uses
	// keeps the "*" patch valid: the last pool's entry goes, and the class is
	// left with the placeholder alone.
	applyAll(t, cluster, proofRender(t, proofDockerClass(ns, []string{"*"}, "placeholder")))
	if _, err := pool(
		"md-a",
	).Apply(context.Background(), classEntryApply(classGVK, ns, "proof"), false); err != nil {
		t.Fatalf("(h) the last pool's entry with a placeholder present: %v", err)
	}
	if got := workerClasses(t, cluster, ns); !slices.Equal(got, []string{"placeholder"}) {
		t.Fatalf("after (h), worker classes = %v, want [placeholder]", got)
	}
	waitUntil(
		t,
		3*time.Minute,
		"TopologyReconciled with the placeholder alone",
		func() (bool, error) {
			return clusterConditionTrue(t, cluster, ns, "proof", "TopologyReconciled")
		},
	)
}
