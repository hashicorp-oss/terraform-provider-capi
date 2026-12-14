// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// workflowsGVR is the Tinkerbell Workflow resource tink-server executes, as
// Tinkerbell v0.28 and later serve it (v0.29: upstream's v1alpha2).
var workflowsGVR = schema.GroupVersionResource{
	Group:    "tinkerbell.org",
	Version:  "v1alpha2",
	Resource: "workflows",
}

// legacyWorkflowsVersion is the only Workflow version Tinkerbell before v0.28
// serves.
const legacyWorkflowsVersion = "v1alpha1"

// activeWorkflowStates are the v1alpha1 Workflow states in which an agent is
// still talking to the tink-server that booted it (upstream and legacy
// spellings).
var activeWorkflowStates = map[string]bool{
	"PREPARING": true, "PENDING": true, "RUNNING": true, "POST": true,
	"STATE_PENDING": true, "STATE_RUNNING": true,
}

// TinkerbellQuiescer implements Quiescer by polling Tinkerbell Workflows in
// the cluster namespace until none is active. A cluster without the Workflow
// CRD (no Tinkerbell) is quiescent.
type TinkerbellQuiescer struct {
	clientFor func(kubeconfigPath string) (dynamic.Interface, error)
}

// NewTinkerbellQuiescer returns a Quiescer backed by the dynamic client.
func NewTinkerbellQuiescer() *TinkerbellQuiescer {
	return &TinkerbellQuiescer{clientFor: buildDynamicClient}
}

// WaitForQuiescence implements Quiescer.
func (q *TinkerbellQuiescer) WaitForQuiescence(
	ctx context.Context,
	mgmtCluster *Cluster,
	namespace string,
	opts WaitOptions,
) error {
	dynClient, err := q.clientFor(mgmtCluster.KubeconfigPath)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", mgmtCluster.Name, err)
	}
	namespace, timeout, pollInterval := waitDefaults(namespace, opts)
	deadline := WaitDeadline(ctx, timeout)
	for {
		active, err := activeWorkflows(ctx, dynClient, namespace)
		if err != nil {
			return err
		}
		if len(active) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return MarkTimedOut(fmt.Errorf(
				"timed out waiting for Tinkerbell workflows to finish in %s: %s",
				namespace,
				strings.Join(active, ", "),
			))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(PollDelay(pollInterval, deadline)):
		}
	}
}

// activeWorkflows lists the names of Workflows still running: v1alpha2's,
// else, where v1alpha2 is not served (Tinkerbell before v0.28), v1alpha1's.
// A missing Workflow CRD means there is no Tinkerbell here and nothing can be
// running.
func activeWorkflows(
	ctx context.Context,
	dynClient dynamic.Interface,
	namespace string,
) ([]string, error) {
	active, err := listActive(ctx, dynClient, workflowsGVR, namespace, workflowUnfinished)
	if apierrors.IsNotFound(err) {
		legacy := workflowsGVR
		legacy.Version = legacyWorkflowsVersion
		active, err = listActive(ctx, dynClient, legacy, namespace, isActiveLegacyWorkflow)
	}
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing Tinkerbell workflows in %s: %w", namespace, err)
	}
	return active, nil
}

func listActive(
	ctx context.Context,
	dynClient dynamic.Interface,
	gvr schema.GroupVersionResource,
	namespace string,
	active func(*unstructured.Unstructured) bool,
) ([]string, error) {
	list, err := dynClient.Resource(gvr).Namespace(namespace).List(ctx, meta_v1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var names []string
	for i := range list.Items {
		if active(&list.Items[i]) {
			names = append(names, list.Items[i].GetName())
		}
	}
	return names, nil
}

// workflowUnfinished reports a v1alpha2 Workflow that has not finished: its
// Succeeded condition is neither True nor False (Pending or Running, or not
// written yet).
func workflowUnfinished(wf *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(wf.Object, "status", "conditions")
	for _, c := range conditions {
		cond, _ := c.(map[string]any)
		if cond["type"] == "Succeeded" {
			return cond["status"] != "True" && cond["status"] != "False"
		}
	}
	return true
}

func isActiveLegacyWorkflow(wf *unstructured.Unstructured) bool {
	state, _, _ := unstructured.NestedString(wf.Object, "status", "state")
	return activeWorkflowStates[strings.ToUpper(state)]
}
