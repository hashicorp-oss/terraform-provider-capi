// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	proofKCP = schema.GroupVersionKind{
		Group: "controlplane.cluster.x-k8s.io", Version: "v1beta2", Kind: "KubeadmControlPlane",
	}
	proofConfigTemplate = schema.GroupVersionKind{
		Group: "bootstrap.cluster.x-k8s.io", Version: "v1beta2", Kind: "KubeadmConfigTemplate",
	}
)

// rollState is what a roll of a pool or the control plane changes: the
// templates the MachineDeployment and the control plane run on, and the
// MachineDeployment's MachineSets.
type rollState struct {
	Infrastructure      string
	Bootstrap           string
	MachineSets         []string
	ControlPlaneMachine string
	PreCommands         []string
}

func readRollState(t *testing.T, c *ObjectClient, ns, entry string) (rollState, error) {
	t.Helper()
	ctx := context.Background()
	md := machineDeployment(t, c, ns, entry)
	if md == nil {
		return rollState{}, fmt.Errorf("no MachineDeployment for %s yet", entry)
	}
	var s rollState
	s.Infrastructure, _, _ = unstructured.NestedString(md.Object,
		"spec", "template", "spec", "infrastructureRef", "name")
	s.Bootstrap, _, _ = unstructured.NestedString(md.Object,
		"spec", "template", "spec", "bootstrap", "configRef", "name")
	sets, err := c.List(ctx, proofGVK(t, c, "MachineSet"), ns,
		"cluster.x-k8s.io/deployment-name="+md.GetName())
	if err != nil {
		return s, err
	}
	for _, ms := range sets {
		s.MachineSets = append(s.MachineSets, ms.GetName())
	}
	slices.Sort(s.MachineSets)
	kcps, err := c.List(ctx, proofKCP, ns, "")
	if err != nil || len(kcps) != 1 {
		return s, fmt.Errorf("control planes: %d, %v", len(kcps), err)
	}
	s.ControlPlaneMachine, _, _ = unstructured.NestedString(kcps[0].Object,
		"spec", "machineTemplate", "spec", "infrastructureRef", "name")
	if s.Bootstrap == "" {
		return s, fmt.Errorf("MachineDeployment %s has no bootstrap template yet", md.GetName())
	}
	tmpl, err := c.Get(ctx, proofConfigTemplate, ns, s.Bootstrap)
	if err != nil {
		return s, err
	}
	s.PreCommands, _, _ = unstructured.NestedStringSlice(tmpl.Object,
		"spec", "template", "spec", "preKubeadmCommands")
	return s, nil
}

// mdObserved reports whether the MachineDeployment for entry has caught up
// with its spec.
func mdObserved(t *testing.T, c *ObjectClient, ns, entry string) bool {
	t.Helper()
	md := machineDeployment(t, c, ns, entry)
	if md == nil {
		return false
	}
	observed, _, _ := unstructured.NestedInt64(md.Object, "status", "observedGeneration")
	return observed == md.GetGeneration()
}

// Proof S1, its CAPD half (docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md
// §11): a class whose worker patch names its worker classes, rewritten to
// select every worker class ("*"), renders the same templates, so nothing
// rolls. A variable change afterwards does roll, which shows the test can
// see one.
func TestProof_WorkerSelectorWildcardRollsNothing(t *testing.T) {
	cluster := proofClient(t, proofAdminConfig(t), "proof/cluster")
	pool := cluster.WithFieldManager("proof/pool/md-0")
	ns := proofNamespace(t, cluster)
	clusterGVK := proofGVK(t, cluster, "Cluster")

	applyAll(t, cluster, proofRender(t, proofDockerClass(ns, []string{"md-0"}, "md-0")))
	applyAll(t, pool, []*unstructured.Unstructured{
		topologyEntry(clusterGVK, ns, "proof", "md-0", "md-0", 0, nil),
	})

	var before rollState
	waitUntil(
		t,
		10*time.Minute,
		"md-0's MachineDeployment on the patched template",
		func() (bool, error) {
			s, err := readRollState(t, cluster, ns, "md-0")
			if err != nil {
				return false, err
			}
			if !slices.Equal(s.PreCommands, []string{"echo proof"}) {
				return false, fmt.Errorf("preKubeadmCommands = %v", s.PreCommands)
			}
			// The MachineDeployment controller creates the first MachineSet
			// after the MachineDeployment: settle on it before comparing.
			if len(s.MachineSets) == 0 || !mdObserved(t, cluster, ns, "md-0") {
				return false, fmt.Errorf("md-0 not settled: %+v", s)
			}
			before = s
			return true, nil
		},
	)
	t.Logf("before: %+v", before)

	applyAll(t, cluster, proofRender(t, proofDockerClass(ns, []string{"*"}, "md-0")))
	classGVK := proofGVK(t, cluster, "ClusterClass")
	waitUntil(t, 3*time.Minute, "the ClusterClass to be reconciled", func() (bool, error) {
		cc, err := cluster.Get(context.Background(), classGVK, ns, "proof")
		if err != nil {
			return false, err
		}
		observed, _, _ := unstructured.NestedInt64(cc.Object, "status", "observedGeneration")
		names, _, _ := unstructured.NestedSlice(cc.Object, "spec", "patches")
		return observed == cc.GetGeneration() && len(names) == 1, nil
	})
	time.Sleep(90 * time.Second) // the topology controller's resync

	after, err := readRollState(t, cluster, ns, "md-0")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("the wildcard selector rolled something:\nbefore %+v\nafter  %+v", before, after)
	}

	// Positive control: a new variable value rotates md-0's bootstrap template.
	changed := proofDockerClass(ns, []string{"*"}, "md-0")
	changed.Variables = map[string]any{"preCommands": []any{"echo changed"}}
	applyAll(t, cluster, objectsOfKind(proofRender(t, changed), "Cluster"))
	waitUntil(t, 3*time.Minute, "md-0 to roll onto the changed template", func() (bool, error) {
		s, err := readRollState(t, cluster, ns, "md-0")
		if err != nil {
			return false, err
		}
		return s.Bootstrap != before.Bootstrap &&
			slices.Equal(s.PreCommands, []string{"echo changed"}), fmt.Errorf("state %+v", s)
	})
}
