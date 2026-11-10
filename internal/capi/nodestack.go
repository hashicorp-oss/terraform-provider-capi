// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

// A bootstrap node can start part of its stack itself: a Kairos node's
// cloud-config writes k3s HelmChart manifests (its Tinkerbell, a load
// balancer) that k3s installs on its own. The provider did not install those
// releases and cannot uninstall them, but it can wait for them and stop them:
// in the handover their pods are removed, so the node's Tinkerbell stops
// answering DHCP before the cluster's own takes over. k3s's helm-controller
// only runs Helm again when the HelmChart object changes, so nothing scales
// them back up before the node is powered off.

// WorkloadSelector names the workloads of one release: a namespace and a
// label selector (app.kubernetes.io/instance=<release> for a Helm chart).
type WorkloadSelector struct {
	Namespace string
	Selector  string
}

func (s WorkloadSelector) String() string { return s.Namespace + "/" + s.Selector }

// NodeStack waits for and stops the workloads a bootstrap node starts itself.
type NodeStack interface {
	// WaitReady waits until every selector matches at least one Deployment,
	// StatefulSet or DaemonSet and all of them are ready.
	WaitReady(ctx context.Context, cluster *Cluster, sel []WorkloadSelector, opts WaitOptions) error
	// Stop scales the matching Deployments and StatefulSets to zero, gives
	// the matching DaemonSets a node selector no node carries, and waits
	// until no pod matches any selector.
	Stop(ctx context.Context, cluster *Cluster, sel []WorkloadSelector, opts WaitOptions) error
}

// stoppedNodeLabel is the node selector a stopped DaemonSet is given.
const stoppedNodeLabel = "capi.terraform.io/stopped"

var (
	deploymentsGVR = schema.GroupVersionResource{
		Group:    "apps",
		Version:  "v1",
		Resource: "deployments",
	}
	statefulSetsGVR = schema.GroupVersionResource{
		Group:    "apps",
		Version:  "v1",
		Resource: "statefulsets",
	}
	daemonSetsGVR = schema.GroupVersionResource{
		Group:    "apps",
		Version:  "v1",
		Resource: "daemonsets",
	}
	podsGVR = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
)

// DynamicNodeStack implements NodeStack with the dynamic client.
type DynamicNodeStack struct {
	clientFor    func(kubeconfigPath string) (dynamic.Interface, error)
	fieldManager string
}

// NewDynamicNodeStack returns a NodeStack backed by the dynamic client.
func NewDynamicNodeStack() *DynamicNodeStack {
	return &DynamicNodeStack{clientFor: buildDynamicClient, fieldManager: DefaultFieldManager}
}

// WaitReady implements NodeStack.
func (s *DynamicNodeStack) WaitReady(
	ctx context.Context,
	cluster *Cluster,
	sel []WorkloadSelector,
	opts WaitOptions,
) error {
	if len(sel) == 0 {
		return nil
	}
	dyn, err := s.clientFor(cluster.KubeconfigPath)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", cluster.Name, err)
	}
	return poll(ctx, opts, func() ([]string, error) {
		var pending []string
		for _, w := range sel {
			p, err := notReady(ctx, dyn, w)
			if err != nil {
				return nil, err
			}
			pending = append(pending, p...)
		}
		return pending, nil
	}, "the bootstrap node's workloads to become ready")
}

// Stop implements NodeStack.
func (s *DynamicNodeStack) Stop(
	ctx context.Context,
	cluster *Cluster,
	sel []WorkloadSelector,
	opts WaitOptions,
) error {
	if len(sel) == 0 {
		return nil
	}
	dyn, err := s.clientFor(cluster.KubeconfigPath)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", cluster.Name, err)
	}
	patch := meta_v1.PatchOptions{FieldManager: s.fieldManager}
	scaleDown := []byte(`{"spec":{"replicas":0}}`)
	unschedule := []byte(
		fmt.Sprintf(
			`{"spec":{"template":{"spec":{"nodeSelector":{%q:"true"}}}}}`,
			stoppedNodeLabel,
		),
	)
	for _, w := range sel {
		for _, step := range []struct {
			gvr  schema.GroupVersionResource
			body []byte
		}{
			{deploymentsGVR, scaleDown},
			{statefulSetsGVR, scaleDown},
			{daemonSetsGVR, unschedule},
		} {
			items, err := listWorkloads(ctx, dyn, step.gvr, w)
			if err != nil {
				return err
			}
			for _, obj := range items {
				_, err := dyn.Resource(step.gvr).Namespace(w.Namespace).
					Patch(ctx, obj.GetName(), k8stypes.MergePatchType, step.body, patch)
				if err != nil && !apierrors.IsNotFound(err) {
					return fmt.Errorf(
						"stopping %s %s/%s: %w",
						obj.GetKind(),
						w.Namespace,
						obj.GetName(),
						err,
					)
				}
			}
		}
	}
	return poll(ctx, opts, func() ([]string, error) {
		var running []string
		for _, w := range sel {
			pods, err := listWorkloads(ctx, dyn, podsGVR, w)
			if err != nil {
				return nil, err
			}
			for _, p := range pods {
				running = append(running, fmt.Sprintf("pod %s/%s", w.Namespace, p.GetName()))
			}
		}
		return running, nil
	}, "the bootstrap node's workloads to stop")
}

// listWorkloads lists the objects of a kind matching a selector. A namespace
// or kind that does not exist yet lists nothing.
func listWorkloads(
	ctx context.Context,
	dyn dynamic.Interface,
	gvr schema.GroupVersionResource,
	w WorkloadSelector,
) ([]unstructured.Unstructured, error) {
	list, err := dyn.Resource(gvr).Namespace(w.Namespace).
		List(ctx, meta_v1.ListOptions{LabelSelector: w.Selector})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf(
			"listing %s in %s (%s): %w",
			gvr.Resource,
			w.Namespace,
			w.Selector,
			err,
		)
	}
	return list.Items, nil
}

// notReady describes what keeps one selector's workloads from being ready;
// nothing matching yet is pending too (k3s installs its HelmCharts after it
// starts).
func notReady(ctx context.Context, dyn dynamic.Interface, w WorkloadSelector) ([]string, error) {
	var pending []string
	found := 0
	for _, gvr := range []schema.GroupVersionResource{deploymentsGVR, statefulSetsGVR, daemonSetsGVR} {
		items, err := listWorkloads(ctx, dyn, gvr, w)
		if err != nil {
			return nil, err
		}
		found += len(items)
		for i := range items {
			if msg := workloadPending(&items[i]); msg != "" {
				pending = append(
					pending,
					fmt.Sprintf("%s/%s %s", w.Namespace, items[i].GetName(), msg),
				)
			}
		}
	}
	if found == 0 {
		pending = append(pending, fmt.Sprintf("%s: no workloads yet", w))
	}
	return pending, nil
}

// workloadPending is why a Deployment, StatefulSet or DaemonSet is not ready,
// or "" when it is.
func workloadPending(obj *unstructured.Unstructured) string {
	gen := obj.GetGeneration()
	observed, _, _ := unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	if observed < gen {
		return "not yet observed"
	}
	status := func(field string) int64 {
		v, _, _ := unstructured.NestedInt64(obj.Object, "status", field)
		return v
	}
	switch obj.GetKind() {
	case "DaemonSet":
		want := status("desiredNumberScheduled")
		if want == 0 || status("numberReady") < want {
			return fmt.Sprintf("%d/%d ready", status("numberReady"), want)
		}
	default:
		want, ok, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
		if !ok {
			want = 1
		}
		got := status("readyReplicas")
		if obj.GetKind() == "Deployment" {
			got = status("availableReplicas")
		}
		if got < want {
			return fmt.Sprintf("%d/%d ready", got, want)
		}
	}
	return ""
}

// poll calls check until it reports nothing pending, the wait times out, or
// ctx ends. A timeout names what was still pending and is marked
// ErrWaitTimeout.
func poll(
	ctx context.Context,
	opts WaitOptions,
	check func() ([]string, error),
	what string,
) error {
	_, timeout, interval := waitDefaults("", opts)
	deadline := WaitDeadline(ctx, timeout)
	for {
		pending, err := check()
		if err != nil {
			return err
		}
		if len(pending) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			sort.Strings(pending)
			return MarkTimedOut(fmt.Errorf(
				"timed out after %s waiting for %s: %s",
				timeout,
				what,
				strings.Join(pending, "; "),
			))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(PollDelay(interval, deadline)):
		}
	}
}
