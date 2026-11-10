// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestNewDynamicWaiter(t *testing.T) {
	w := NewDynamicWaiter()
	if w == nil {
		t.Fatal("expected non-nil waiter")
	}
}

func TestHasCondition_True(t *testing.T) {
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"status": map[string]any{
				"conditions": []any{
					map[string]any{
						"type":   "Ready",
						"status": "True",
					},
					map[string]any{
						"type":   "Available",
						"status": "False",
					},
				},
			},
		},
	}

	if !hasCondition(obj, "Ready", "True") {
		t.Error("expected Ready=True to match")
	}
	if hasCondition(obj, "Available", "True") {
		t.Error("expected Available=True to not match (status is False)")
	}
	if !hasCondition(obj, "Available", "False") {
		t.Error("expected Available=False to match")
	}
}

func TestHasCondition_NotFound(t *testing.T) {
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"status": map[string]any{
				"conditions": []any{
					map[string]any{
						"type":   "Ready",
						"status": "True",
					},
				},
			},
		},
	}

	if hasCondition(obj, "NonExistent", "True") {
		t.Error("expected NonExistent condition to not match")
	}
}

func TestHasCondition_NoConditions(t *testing.T) {
	obj := &unstructured.Unstructured{
		Object: map[string]any{},
	}
	if hasCondition(obj, "Ready", "True") {
		t.Error("expected no conditions to match on empty object")
	}
}

func TestHasCondition_EmptyStatus(t *testing.T) {
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"status": map[string]any{},
		},
	}
	if hasCondition(obj, "Ready", "True") {
		t.Error("expected no conditions to match on empty status")
	}
}

func TestHasCondition_EmptyConditionsList(t *testing.T) {
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"status": map[string]any{
				"conditions": []any{},
			},
		},
	}
	if hasCondition(obj, "Ready", "True") {
		t.Error("expected no conditions to match on empty conditions list")
	}
}

// fakeWaiter returns a DynamicWaiter whose client serves the given objects
// plus a core Cluster CRD whose storage version is coreVersion.
func fakeWaiter(
	t *testing.T,
	coreVersion string,
	objs ...*unstructured.Unstructured,
) *DynamicWaiter {
	t.Helper()
	w, _ := fakeWaiterClient(t, coreVersion, objs...)
	return w
}

// fakeWaiterClient is fakeWaiter with the fake client, for reactors.
func fakeWaiterClient(
	t *testing.T,
	coreVersion string,
	objs ...*unstructured.Unstructured,
) (*DynamicWaiter, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	crd := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   map[string]any{"name": "clusters.cluster.x-k8s.io"},
		"spec": map[string]any{
			"group": "cluster.x-k8s.io",
			"versions": []any{
				map[string]any{
					"name":    "v1beta1",
					"served":  true,
					"storage": coreVersion == "v1beta1",
				},
				map[string]any{
					"name":    "v1beta2",
					"served":  true,
					"storage": coreVersion == "v1beta2",
				},
			},
		},
	}}
	all := append([]runtime.Object{crd}, toRuntimeObjects(objs)...)
	listKinds := map[schema.GroupVersionResource]string{}
	for _, v := range []string{"v1beta1", "v1beta2"} {
		listKinds[schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: v, Resource: "machinedeployments"}] = "MachineDeploymentList"
		listKinds[schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: v, Resource: "clusters"}] = "ClusterList"
		listKinds[schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: v, Resource: "machines"}] = "MachineList"
	}
	listKinds[helmChartProxiesGVR] = "HelmChartProxyList"
	listKinds[helmReleaseProxiesGVR] = "HelmReleaseProxyList"
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		listKinds,
		all...)
	return &DynamicWaiter{
		clientFor: func(string) (dynamic.Interface, error) { return client, nil },
	}, client
}

// failingReads makes every read of clusters answer err, counting them.
func failingReads(fake *dynamicfake.FakeDynamicClient, err error) *atomic.Int32 {
	var reads atomic.Int32
	fake.PrependReactor(
		"get",
		"clusters",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			reads.Add(1)
			return true, nil, err
		},
	)
	return &reads
}

var (
	forbidden = apierrors.NewForbidden(
		schema.GroupResource{Group: "cluster.x-k8s.io", Resource: "clusters"},
		"acc",
		errors.New("User \"ci\" cannot get resource \"clusters\""),
	)
	connectionRefused = errors.New("dial tcp 10.0.0.10:6443: connect: connection refused")
)

// A read the API refuses cannot heal by waiting: the wait ends on the first
// poll with the refusal, not after the whole budget with "object not found".
func TestDynamicWaiter_FailsFastWhenTheReadIsForbidden(t *testing.T) {
	for name, wait := range map[string]func(*DynamicWaiter, context.Context) error{
		"any condition": func(w *DynamicWaiter, ctx context.Context) error {
			return w.WaitForClusterReady(ctx, &Cluster{}, "acc", "capi", fastWait)
		},
		"all conditions": func(w *DynamicWaiter, ctx context.Context) error {
			opts := fastWait
			opts.Conditions = []string{"Available"}
			return w.WaitForClusterReady(ctx, &Cluster{}, "acc", "capi", opts)
		},
		"control plane": func(w *DynamicWaiter, ctx context.Context) error {
			return w.WaitForControlPlane(ctx, &Cluster{}, "acc", "capi", fastWait)
		},
		"deleted": func(w *DynamicWaiter, ctx context.Context) error {
			return w.WaitForClusterDeleted(ctx, &Cluster{}, "acc", "capi", fastWait)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, fake := fakeWaiterClient(t, "v1beta2", clusterObject("v1beta2", "acc", "capi"))
			reads := failingReads(fake, forbidden)
			start := time.Now()
			err := wait(w, context.Background())
			if err == nil || !apierrors.IsForbidden(err) ||
				!strings.Contains(err.Error(), "cannot get resource") {
				t.Fatalf("err = %v, want the 403 itself", err)
			}
			if errors.Is(err, ErrWaitTimeout) {
				t.Errorf("err = %v: a refused read is a failure, not a timeout", err)
			}
			if n := reads.Load(); n != 1 {
				t.Errorf("%d reads, want the wait to end on the first", n)
			}
			if time.Since(start) > fastWait.Timeout/2 {
				t.Error("the wait polled on instead of ending at once")
			}
		})
	}
}

// Errors a scaling control plane answers with (refused connections, 5xx)
// keep the wait polling, and it passes once the object answers.
func TestDynamicWaiter_WaitForClusterReady_PollsThroughTransientErrors(t *testing.T) {
	w, fake := fakeWaiterClient(t, "v1beta2", clusterObject("v1beta2", "acc", "capi", "Available"))
	var reads atomic.Int32
	fake.PrependReactor(
		"get",
		"clusters",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			if reads.Add(1) <= 3 {
				return true, nil, apierrors.NewServiceUnavailable("etcd leader changed")
			}
			return false, nil, nil
		},
	)
	if err := w.WaitForClusterReady(
		context.Background(),
		&Cluster{},
		"acc",
		"capi",
		fastWait,
	); err != nil {
		t.Fatalf("a 503 while the API comes up must not end the wait: %v", err)
	}
	if n := reads.Load(); n < 4 {
		t.Errorf("%d reads, want the wait to poll past the failures", n)
	}
}

// A wait whose object was never read reports and records the last read
// failure, not "object not found" with a NotFound reason.
func TestDynamicWaiter_TimeoutReportsTheLastReadError(t *testing.T) {
	for name, opts := range map[string]WaitOptions{
		"any condition":  fastWait,
		"all conditions": {Timeout: fastWait.Timeout, PollInterval: fastWait.PollInterval, Conditions: []string{"Available"}},
	} {
		t.Run(name, func(t *testing.T) {
			w, fake := fakeWaiterClient(t, "v1beta2", clusterObject("v1beta2", "acc", "capi"))
			failingReads(fake, connectionRefused)
			op := NewOperation()
			err := w.WaitForClusterReady(
				WithOperation(context.Background(), op),
				&Cluster{},
				"acc",
				"capi",
				opts,
			)
			if !errors.Is(err, ErrWaitTimeout) || !errors.Is(err, connectionRefused) ||
				!strings.Contains(err.Error(), "last read failed: dial tcp") ||
				strings.Contains(err.Error(), "object not found") {
				t.Fatalf("err = %v, want a timeout carrying the read failure", err)
			}
			f := op.Record().Failures
			if len(f) != 1 || f[0].Reason != "ReadFailed" || f[0].Object != "Cluster capi/acc" ||
				!strings.Contains(f[0].Message, "connection refused") {
				t.Errorf("failures = %+v, want one ReadFailed with the error", f)
			}
		})
	}
}

// A connection error keeps its chain through the waiter's wrapping, so a
// context deadline met while connecting is recorded as a timeout.
func TestDynamicWaiter_ConnectErrorKeepsItsChain(t *testing.T) {
	w := &DynamicWaiter{clientFor: func(string) (dynamic.Interface, error) {
		return nil, fmt.Errorf("loading kubeconfig: %w", context.DeadlineExceeded)
	}}
	err := w.WaitForControlPlane(context.Background(), &Cluster{}, "acc", "capi", fastWait)
	if !errors.Is(err, ErrClusterNotReady) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want ErrClusterNotReady wrapping the deadline", err)
	}
	if got := WaitOutcome(err); got != WaitTimedOut {
		t.Errorf("WaitOutcome = %s, want %s", got, WaitTimedOut)
	}
}

func TestDynamicWaiter_WaitForClusterDeleted(t *testing.T) {
	gone := fakeWaiter(t, "v1beta2")
	start := time.Now()
	if err := gone.WaitForClusterDeleted(
		context.Background(),
		&Cluster{},
		"acc",
		"capi",
		fastWait,
	); err != nil {
		t.Fatalf("an absent Cluster is deleted: %v", err)
	}
	if time.Since(start) > fastWait.Timeout/2 {
		t.Error("an absent Cluster must return at once")
	}

	still := fakeWaiter(t, "v1beta2", clusterObject("v1beta2", "acc", "capi"))
	err := still.WaitForClusterDeleted(context.Background(), &Cluster{}, "acc", "capi", fastWait)
	if !errors.Is(err, ErrClusterNotDeleted) || !errors.Is(err, ErrWaitTimeout) ||
		!strings.Contains(err.Error(), "capi/acc still exists") {
		t.Errorf("err = %v, want a timeout marked as such naming the Cluster", err)
	}
	if got := WaitOutcome(err); got != WaitTimedOut {
		t.Errorf("WaitOutcome = %s, want %s", got, WaitTimedOut)
	}

	// Reads that keep failing: the Cluster is not confirmed gone, and the
	// timeout says why.
	unread, fake := fakeWaiterClient(t, "v1beta2", clusterObject("v1beta2", "acc", "capi"))
	failingReads(fake, connectionRefused)
	err = unread.WaitForClusterDeleted(context.Background(), &Cluster{}, "acc", "capi", fastWait)
	if !errors.Is(err, ErrClusterNotDeleted) || !errors.Is(err, ErrWaitTimeout) ||
		!strings.Contains(err.Error(), "not confirmed gone") ||
		!strings.Contains(err.Error(), "connection refused") {
		t.Errorf("err = %v, want a timeout carrying the last read failure", err)
	}
}

func helmChartProxyObject(name, namespace string, matching ...string) *unstructured.Unstructured {
	refs := make([]any, 0, len(matching))
	for _, m := range matching {
		refs = append(refs, map[string]any{"name": m, "namespace": namespace})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "addons.cluster.x-k8s.io/v1alpha1",
		"kind":       "HelmChartProxy",
		"metadata":   map[string]any{"name": name, "namespace": namespace},
		"status":     map[string]any{"matchingClusters": refs},
	}}
}

func helmReleaseProxyObject(
	name, namespace, proxy, clusterName, status, ready, message string,
) *unstructured.Unstructured {
	rel := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "addons.cluster.x-k8s.io/v1alpha1",
		"kind":       "HelmReleaseProxy",
		"metadata": map[string]any{
			"name": name, "namespace": namespace,
			"ownerReferences": []any{map[string]any{
				"apiVersion": "addons.cluster.x-k8s.io/v1alpha1",
				"kind":       "HelmChartProxy",
				"name":       proxy,
				"uid":        "uid-" + proxy,
			}},
		},
		"spec": map[string]any{
			"clusterRef": map[string]any{"name": clusterName, "namespace": namespace},
		},
		"status": map[string]any{
			"status": status,
			"conditions": []any{
				map[string]any{"type": "Ready", "status": ready, "message": message},
			},
		},
	}}
	return rel
}

// The addons gate before the move: every HelmChartProxy that selected the
// cluster needs a Ready HelmReleaseProxy for it; proxies that selected
// other clusters, and a management cluster without CAAPH, gate nothing.
func TestDynamicWaiter_WaitForAddons(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		objs []*unstructured.Unstructured
		want string // "" for ready
	}{
		{"no CAAPH objects", nil, ""},
		{
			"proxy for another cluster",
			[]*unstructured.Unstructured{helmChartProxyObject("cilium", "capi", "other")},
			"",
		},
		{
			"no release yet",
			[]*unstructured.Unstructured{helmChartProxyObject("cilium", "capi", "acc")},
			"cilium: no HelmReleaseProxy yet",
		},
		{
			"release not ready",
			[]*unstructured.Unstructured{
				helmChartProxyObject("cilium", "capi", "acc"),
				helmReleaseProxyObject("cilium-acc", "capi", "cilium", "acc",
					"failed", "False", "chart not found"),
			},
			"cilium: failed: chart not found",
		},
		{
			"release of another proxy",
			[]*unstructured.Unstructured{
				helmChartProxyObject("cilium", "capi", "acc"),
				helmReleaseProxyObject(
					"metallb-acc",
					"capi",
					"metallb",
					"acc",
					"deployed",
					"True",
					"",
				),
			},
			"cilium: no HelmReleaseProxy yet",
		},
		{
			"release ready",
			[]*unstructured.Unstructured{
				helmChartProxyObject("cilium", "capi", "acc", "other"),
				helmReleaseProxyObject(
					"cilium-acc",
					"capi",
					"cilium",
					"acc",
					"deployed",
					"True",
					"",
				),
			},
			"",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := fakeWaiter(t, "v1beta2", tc.objs...)
			err := w.WaitForAddons(ctx, &Cluster{}, "acc", "capi", fastWait)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("addons ready: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrWaitTimeout) || !errors.Is(err, ErrClusterNotReady) ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a timeout naming %q", err, tc.want)
			}
		})
	}
}

// Without the HelmReleaseProxy CRD the releases list is NotFound: a matched
// proxy is pending (no release can exist), not a nil dereference.
func TestDynamicWaiter_WaitForAddons_WithoutTheReleaseCRD(t *testing.T) {
	w, fake := fakeWaiterClient(t, "v1beta2", helmChartProxyObject("cilium", "capi", "acc"))
	fake.PrependReactor(
		"list",
		"helmreleaseproxies",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewNotFound(
				schema.GroupResource{
					Group:    "addons.cluster.x-k8s.io",
					Resource: "helmreleaseproxies",
				},
				"",
			)
		},
	)
	err := w.WaitForAddons(context.Background(), &Cluster{}, "acc", "capi", fastWait)
	if !errors.Is(err, ErrWaitTimeout) ||
		!strings.Contains(err.Error(), "cilium: no HelmReleaseProxy yet") {
		t.Fatalf("err = %v, want the proxy reported pending", err)
	}
}

func toRuntimeObjects(objs []*unstructured.Unstructured) []runtime.Object {
	out := make([]runtime.Object, 0, len(objs))
	for _, o := range objs {
		out = append(out, o)
	}
	return out
}

func clusterObject(
	version, name, namespace string,
	conditions ...string,
) *unstructured.Unstructured {
	var conds []any
	for _, c := range conditions {
		conds = append(conds, map[string]any{"type": c, "status": "True"})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cluster.x-k8s.io/" + version,
		"kind":       "Cluster",
		"metadata":   map[string]any{"name": name, "namespace": namespace},
		"status":     map[string]any{"conditions": conds},
	}}
}

func machineDeploymentObject(
	version, name, namespace, clusterName string,
	replicas, ready int64,
) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cluster.x-k8s.io/" + version,
		"kind":       "MachineDeployment",
		"metadata": map[string]any{
			"name": name, "namespace": namespace,
			"labels": map[string]any{"cluster.x-k8s.io/cluster-name": clusterName},
		},
		"spec":   map[string]any{"replicas": replicas},
		"status": map[string]any{"readyReplicas": ready},
	}}
}

var fastWait = WaitOptions{Timeout: 200 * time.Millisecond, PollInterval: 5 * time.Millisecond}

func TestDynamicWaiter_WaitForControlPlane_UsesClusterInitializedCondition(t *testing.T) {
	w := fakeWaiter(
		t,
		"v1beta2",
		clusterObject("v1beta2", "acc", "capi", "ControlPlaneInitialized"),
	)
	if err := w.WaitForControlPlane(
		context.Background(),
		&Cluster{},
		"acc",
		"capi",
		fastWait,
	); err != nil {
		t.Fatalf("control plane should be ready from the Cluster condition alone: %v", err)
	}
}

func TestDynamicWaiter_WaitForControlPlane_TimesOutWithoutCondition(t *testing.T) {
	w := fakeWaiter(t, "v1beta2", clusterObject("v1beta2", "acc", "capi"))
	err := w.WaitForControlPlane(context.Background(), &Cluster{}, "acc", "capi", fastWait)
	if !errors.Is(err, ErrClusterNotReady) {
		t.Fatalf("expected ErrClusterNotReady, got %v", err)
	}
}

func TestDynamicWaiter_WaitForControlPlane_UsesDiscoveredCoreVersion(t *testing.T) {
	// The Cluster only exists at v1beta1; a hardcoded v1beta2 read would miss it.
	w := fakeWaiter(
		t,
		"v1beta1",
		clusterObject("v1beta1", "old", "default", "ControlPlaneInitialized"),
	)
	if err := w.WaitForControlPlane(
		context.Background(),
		&Cluster{},
		"old",
		"default",
		fastWait,
	); err != nil {
		t.Fatalf("expected the v1beta1 cluster to be found: %v", err)
	}
}

func TestDynamicWaiter_WaitForClusterReady_AcceptsAvailableOrReady(t *testing.T) {
	v2 := fakeWaiter(t, "v1beta2", clusterObject("v1beta2", "acc", "capi", "Available"))
	if err := v2.WaitForClusterReady(
		context.Background(),
		&Cluster{},
		"acc",
		"capi",
		fastWait,
	); err != nil {
		t.Errorf("v1beta2 Available=True should satisfy readiness: %v", err)
	}
	v1 := fakeWaiter(t, "v1beta1", clusterObject("v1beta1", "old", "default", "Ready"))
	if err := v1.WaitForClusterReady(
		context.Background(),
		&Cluster{},
		"old",
		"default",
		fastWait,
	); err != nil {
		t.Errorf("v1beta1 Ready=True should satisfy readiness: %v", err)
	}
	notYet := fakeWaiter(
		t,
		"v1beta2",
		clusterObject("v1beta2", "acc", "capi", "ControlPlaneInitialized"),
	)
	if err := notYet.WaitForClusterReady(
		context.Background(),
		&Cluster{},
		"acc",
		"capi",
		fastWait,
	); !errors.Is(
		err,
		ErrClusterNotReady,
	) {
		t.Errorf("an initialized but unavailable cluster must time out, got %v", err)
	}
}

func TestDynamicWaiter_WaitForWorkers_UsesDiscoveredCoreVersion(t *testing.T) {
	w := fakeWaiter(
		t,
		"v1beta1",
		machineDeploymentObject("v1beta1", "old-md-0", "default", "old", 2, 2),
	)
	if err := w.WaitForWorkers(
		context.Background(),
		&Cluster{},
		"old",
		"default",
		fastWait,
	); err != nil {
		t.Fatalf("expected the v1beta1 machine deployment to count as ready: %v", err)
	}
}

func TestWaitDeadline(t *testing.T) {
	// No deadline on the context: the timeout alone.
	if d := time.Until(WaitDeadline(context.Background(), time.Minute)); d < 59*time.Second ||
		d > time.Minute {
		t.Errorf("without a context deadline: %v", d)
	}
	// The operation's whole budget: a tenth of it is left unspent.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if d := time.Until(WaitDeadline(ctx, time.Minute)); d < 53*time.Second ||
		d > 54*time.Second {
		t.Errorf("a minute's budget: the wait ends after %v, want 54s", d)
	}
	// At most 30s of a long budget.
	long, cancelLong := context.WithTimeout(context.Background(), time.Hour)
	defer cancelLong()
	if d := time.Until(WaitDeadline(long, 2*time.Hour)); d < time.Hour-31*time.Second ||
		d > time.Hour-30*time.Second+time.Second {
		t.Errorf("an hour's budget: the wait ends after %v, want 59m30s", d)
	}
	// A shorter timeout than the budget is kept.
	if d := time.Until(WaitDeadline(long, time.Minute)); d > time.Minute {
		t.Errorf("a shorter timeout: %v", d)
	}
}

func TestPollDelay(t *testing.T) {
	deadline := time.Now().Add(time.Second)
	if d := PollDelay(15*time.Second, deadline); d > time.Second {
		t.Errorf("a sleep past the deadline is cut to it, got %v", d)
	}
	if d := PollDelay(5*time.Millisecond, deadline); d != 5*time.Millisecond {
		t.Errorf("a sleep inside the deadline is kept, got %v", d)
	}
	if d := PollDelay(time.Second, time.Now().Add(-time.Second)); d != 0 {
		t.Errorf("a passed deadline sleeps 0, got %v", d)
	}
}

// A wait whose timeout is the operation's whole budget (what capi_cluster
// passes) times out on its own deadline, before the context's: it reports
// and records the conditions it waited for, with the controller's reason,
// instead of a bare "context deadline exceeded", and the context is still
// live for the caller to read more and save state.
func TestDynamicWaiter_WaitForClusterReady_DiagnosesWhenTheBudgetRunsOut(t *testing.T) {
	cluster := clusterObject("v1beta2", "acc", "capi")
	cluster.Object["status"] = map[string]any{"conditions": []any{
		map[string]any{
			"type":    "ControlPlaneInitialized",
			"status":  "False",
			"reason":  "NotInitialized",
			"message": "Control plane not yet initialized",
		},
	}}
	w := fakeWaiter(t, "v1beta2", cluster)
	op := NewOperation()
	ctx, cancel := context.WithTimeout(
		WithOperation(context.Background(), op),
		500*time.Millisecond,
	)
	defer cancel()
	err := w.WaitForClusterReady(ctx, &Cluster{}, "acc", "capi", WaitOptions{
		Conditions:   []string{"ControlPlaneInitialized"},
		Timeout:      500 * time.Millisecond,
		PollInterval: time.Hour,
	})
	if ctx.Err() != nil {
		t.Errorf("the wait spent the whole budget: %v", ctx.Err())
	}
	if !errors.Is(err, ErrWaitTimeout) || !errors.Is(err, ErrClusterNotReady) {
		t.Fatalf("err = %v, want a wait timeout", err)
	}
	want := "ControlPlaneInitialized=False (NotInitialized): Control plane not yet initialized"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want it to name %q", err, want)
	}
	rec := op.Record()
	if len(rec.Failures) != 1 ||
		rec.Failures[0].Reason != "ControlPlaneInitialized=False (NotInitialized)" ||
		rec.Failures[0].Message != "Control plane not yet initialized" {
		t.Errorf("failures = %+v", rec.Failures)
	}
}

func machineObject(name, clusterName, node, phase string) *unstructured.Unstructured {
	status := map[string]any{"phase": phase}
	if node != "" {
		status["nodeRef"] = map[string]any{"name": node}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cluster.x-k8s.io/v1beta2",
		"kind":       "Machine",
		"metadata": map[string]any{
			"name":      name,
			"namespace": "tinkerbell",
			"labels":    map[string]any{clusterNameLabel: clusterName},
		},
		"status": status,
	}}
}

// clusterctl move refuses a Machine without a Node; the wait names the ones
// still without one and records them, and passes once every Machine of the
// cluster (and only of that cluster) has one.
func TestDynamicWaiter_WaitForMachineNodes(t *testing.T) {
	w := fakeWaiter(
		t,
		"v1beta2",
		machineObject("cp-a", "bm", "node-a", "Running"),
		machineObject("cp-b", "bm", "", "Provisioned"),
		machineObject("other", "elsewhere", "", "Provisioning"),
	)
	op := NewOperation()
	ctx := WithOperation(context.Background(), op)
	err := w.WaitForMachineNodes(ctx, &Cluster{}, "bm", "tinkerbell", fastWait)
	if !errors.Is(err, ErrWaitTimeout) || !strings.Contains(err.Error(), "cp-b (Provisioned)") ||
		strings.Contains(err.Error(), "cp-a") || strings.Contains(err.Error(), "other") {
		t.Fatalf("err = %v, want a timeout naming cp-b only", err)
	}
	if f := op.Record().Failures; len(f) != 1 || f[0].Object != "Machine tinkerbell/cp-b" ||
		f[0].Reason != "NoNode" {
		t.Errorf("failures = %+v", f)
	}

	linked := fakeWaiter(
		t,
		"v1beta2",
		machineObject("cp-a", "bm", "node-a", "Running"),
		machineObject("other", "elsewhere", "", "Provisioning"),
	)
	if err := linked.WaitForMachineNodes(
		context.Background(),
		&Cluster{},
		"bm",
		"tinkerbell",
		fastWait,
	); err != nil {
		t.Errorf("every machine of bm has its node: %v", err)
	}
}
