// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// recordingNodeStack records the manager's calls into the pivot mocks' event
// list.
type recordingNodeStack struct{ pm *pivotMocks }

func (r recordingNodeStack) WaitReady(
	_ context.Context,
	c *Cluster,
	sel []WorkloadSelector,
	_ WaitOptions,
) error {
	r.pm.events = append(r.pm.events, "workloads-ready:"+c.Name+":"+selectorNames(sel))
	return nil
}

func (r recordingNodeStack) Stop(
	_ context.Context,
	c *Cluster,
	sel []WorkloadSelector,
	_ WaitOptions,
) error {
	r.pm.events = append(r.pm.events, "workloads-stop:"+c.Name+":"+selectorNames(sel))
	return nil
}

func selectorNames(sel []WorkloadSelector) string {
	out := make([]string, 0, len(sel))
	for _, s := range sel {
		out = append(out, s.String())
	}
	return strings.Join(out, "+")
}

func nodeWorkloads() []WorkloadSelector {
	return []WorkloadSelector{
		{Namespace: "metallb-system", Selector: "app.kubernetes.io/instance=metallb"},
		{Namespace: "tinkerbell", Selector: "app.kubernetes.io/instance=tinkerbell"},
	}
}

// A node that starts its own Tinkerbell: the manager waits for it before
// the cluster objects and stops it in the handover, where installed
// bootstrap addons are uninstalled, before the cluster's own stack is
// waited for.
func TestManager_CreateCluster_Pivot_NodeStartedWorkloads(t *testing.T) {
	mgr, pm := newPivotMocks()
	mgr.nodeStack = recordingNodeStack{pm}
	opts := pivotOptions()
	opts.BootstrapAddons = AddonSet{}
	opts.BootstrapWorkloads = nodeWorkloads()
	if _, err := mgr.CreateCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	sel := selectorNames(nodeWorkloads())
	order := []string{
		"init:tinkerbell-bm-bootstrap",
		"workloads-ready:tinkerbell-bm-bootstrap:" + sel,
		"apply:tinkerbell-bm-bootstrap:cluster",
		"quiesce:tinkerbell-bm-bootstrap",
		"workloads-stop:tinkerbell-bm-bootstrap:" + sel,
		"wait-addons:tinkerbell-bm-bootstrap:bm",
		"move:tinkerbell-bm-bootstrap>bm",
		"delete-bootstrap:tinkerbell-bm-bootstrap",
	}
	at := 0
	for _, e := range pm.events {
		if at < len(order) && e == order[at] {
			at++
		}
		if strings.HasPrefix(e, "uninstall:") {
			t.Errorf("nothing was installed, so nothing is uninstalled: %s", e)
		}
	}
	if at != len(order) {
		t.Errorf(
			"events %v do not contain %v in order (stopped at %q)",
			pm.events,
			order,
			order[at],
		)
	}

	// A resume after the handover stopped them neither waits for them nor
	// stops them again.
	mgr, pm = newPivotMocks()
	mgr.nodeStack = recordingNodeStack{pm}
	opts.Checkpoint = &Checkpoint{Steps: []Step{StepBootstrapAddonsRemoved}}
	if _, err := mgr.CreateCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	for _, e := range pm.events {
		if strings.HasPrefix(e, "workloads-") {
			t.Errorf("the stopped workloads are left alone on a resume, got %s", e)
		}
	}
}

var nodeStackKinds = map[schema.GroupVersionResource]string{
	deploymentsGVR:  "DeploymentList",
	statefulSetsGVR: "StatefulSetList",
	daemonSetsGVR:   "DaemonSetList",
	podsGVR:         "PodList",
}

func workload(kind, namespace, name string, fields map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	apiVersion := "apps/v1"
	if kind == "Pod" {
		apiVersion = "v1"
	}
	obj.SetAPIVersion(apiVersion)
	obj.SetKind(kind)
	obj.SetNamespace(namespace)
	obj.SetName(name)
	obj.SetLabels(map[string]string{"app.kubernetes.io/instance": strings.SplitN(name, "-", 2)[0]})
	obj.SetGeneration(1)
	for k, v := range fields {
		obj.Object[k] = v
	}
	return obj
}

func fakeNodeStack(objs ...runtime.Object) (*DynamicNodeStack, *dynamicfake.FakeDynamicClient) {
	fake := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		nodeStackKinds,
		objs...)
	return &DynamicNodeStack{
		clientFor:    func(string) (dynamic.Interface, error) { return fake, nil },
		fieldManager: DefaultFieldManager,
	}, fake
}

var stackWait = WaitOptions{Timeout: 2 * time.Second, PollInterval: 5 * time.Millisecond}

func TestDynamicNodeStack_WaitReady(t *testing.T) {
	ready := workload("Deployment", "tinkerbell", "tinkerbell", map[string]any{
		"spec":   map[string]any{"replicas": int64(1)},
		"status": map[string]any{"observedGeneration": int64(1), "availableReplicas": int64(1)},
	})
	speaker := workload("DaemonSet", "metallb-system", "metallb-speaker", map[string]any{
		"status": map[string]any{
			"observedGeneration":     int64(1),
			"desiredNumberScheduled": int64(1),
			"numberReady":            int64(1),
		},
	})
	stack, _ := fakeNodeStack(ready, speaker)
	sel := []WorkloadSelector{
		{Namespace: "tinkerbell", Selector: "app.kubernetes.io/instance=tinkerbell"},
		{Namespace: "metallb-system", Selector: "app.kubernetes.io/instance=metallb"},
	}
	if err := stack.WaitReady(context.Background(), &Cluster{}, sel, stackWait); err != nil {
		t.Fatalf("ready workloads: %v", err)
	}

	// Not available yet, and a release k3s has not installed at all.
	notYet := workload("Deployment", "tinkerbell", "tinkerbell", map[string]any{
		"spec":   map[string]any{"replicas": int64(1)},
		"status": map[string]any{"observedGeneration": int64(1), "availableReplicas": int64(0)},
	})
	stack, _ = fakeNodeStack(notYet)
	err := stack.WaitReady(
		context.Background(),
		&Cluster{},
		sel,
		WaitOptions{Timeout: 20 * time.Millisecond, PollInterval: 5 * time.Millisecond},
	)
	if err == nil {
		t.Fatal("WaitReady returned for an unavailable Deployment and a missing release")
	}
	if !errors.Is(err, ErrWaitTimeout) {
		t.Errorf("err = %v: running out of time is a timeout, not a failure", err)
	}
	for _, want := range []string{"tinkerbell/tinkerbell 0/1 ready", "metallb-system/app.kubernetes.io/instance=metallb: no workloads yet"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// Stop scales Deployments to zero, unschedules DaemonSets, leaves other
// releases alone, and returns once no pod matches.
func TestDynamicNodeStack_Stop(t *testing.T) {
	tink := workload(
		"Deployment",
		"tinkerbell",
		"tinkerbell",
		map[string]any{"spec": map[string]any{"replicas": int64(1)}},
	)
	other := workload(
		"Deployment",
		"tinkerbell",
		"other",
		map[string]any{"spec": map[string]any{"replicas": int64(1)}},
	)
	speaker := workload("DaemonSet", "metallb-system", "metallb-speaker", map[string]any{
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{}}},
	})
	pod := workload("Pod", "tinkerbell", "tinkerbell-abc12", nil)
	stack, fake := fakeNodeStack(tink, other, speaker, pod)

	// The pod goes once the Deployment has been scaled down.
	var lists atomic.Int32
	fake.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if lists.Add(1) == 2 {
			_ = fake.Tracker().Delete(podsGVR, "tinkerbell", "tinkerbell-abc12")
		}
		return false, nil, nil
	})

	sel := []WorkloadSelector{
		{Namespace: "tinkerbell", Selector: "app.kubernetes.io/instance=tinkerbell"},
		{Namespace: "metallb-system", Selector: "app.kubernetes.io/instance=metallb"},
	}
	if err := stack.Stop(context.Background(), &Cluster{}, sel, stackWait); err != nil {
		t.Fatal(err)
	}
	get := func(gvr schema.GroupVersionResource, ns, name string) *unstructured.Unstructured {
		obj, err := fake.Resource(gvr).Namespace(ns).Get(context.Background(), name, metaGetOptions)
		if err != nil {
			t.Fatal(err)
		}
		return obj
	}
	if r, _, _ := unstructured.NestedInt64(
		get(deploymentsGVR, "tinkerbell", "tinkerbell").Object,
		"spec",
		"replicas",
	); r != 0 {
		t.Errorf("tinkerbell replicas = %d, want 0", r)
	}
	if r, _, _ := unstructured.NestedInt64(
		get(deploymentsGVR, "tinkerbell", "other").Object,
		"spec",
		"replicas",
	); r != 1 {
		t.Errorf("a Deployment of another release was scaled: replicas = %d", r)
	}
	sel2, _, _ := unstructured.NestedStringMap(
		get(daemonSetsGVR, "metallb-system", "metallb-speaker").Object,
		"spec",
		"template",
		"spec",
		"nodeSelector",
	)
	if sel2[stoppedNodeLabel] != "true" {
		t.Errorf("speaker nodeSelector = %v, want %s", sel2, stoppedNodeLabel)
	}
}

var metaGetOptions = meta_v1.GetOptions{}
