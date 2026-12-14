// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"strings"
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

// workflow is a v1alpha1 Workflow in the given state, as Tinkerbell before
// v0.28 serves it.
func workflow(name, state string) *unstructured.Unstructured {
	wf := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "tinkerbell.org/v1alpha1", "kind": "Workflow",
		"metadata": map[string]any{"name": name, "namespace": "tinkerbell"},
	}}
	if state != "" {
		wf.Object["status"] = map[string]any{"state": state}
	}
	return wf
}

// workflowV2 is a v1alpha2 Workflow whose Succeeded condition has the given
// status and reason; an empty status is a Workflow with no condition yet.
func workflowV2(name, status, reason string) *unstructured.Unstructured {
	wf := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "tinkerbell.org/v1alpha2", "kind": "Workflow",
		"metadata": map[string]any{"name": name, "namespace": "tinkerbell"},
	}}
	if status != "" {
		wf.Object["status"] = map[string]any{"conditions": []any{map[string]any{
			"type": "Succeeded", "status": status, "reason": reason,
		}}}
	}
	return wf
}

var legacyWorkflowsGVR = schema.GroupVersionResource{
	Group: "tinkerbell.org", Version: "v1alpha1", Resource: "workflows",
}

func fakeDynamic(objs ...runtime.Object) dynamic.Interface { return newFakeDynamic(objs...) }

func newFakeDynamic(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	scheme := runtime.NewScheme()
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		scheme,
		map[schema.GroupVersionResource]string{
			workflowsGVR:       "WorkflowList",
			legacyWorkflowsGVR: "WorkflowList",
		},
		objs...)
}

// notServed makes the fake answer a list of the Workflows at version with
// NotFound, as an API server without that version does.
func notServed(c *dynamicfake.FakeDynamicClient, version string) *dynamicfake.FakeDynamicClient {
	c.PrependReactor("list", "workflows", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetResource().Version != version {
			return false, nil, nil
		}
		return true, nil, apierrors.NewNotFound(
			schema.GroupResource{Group: "tinkerbell.org", Resource: "workflows"}, "",
		)
	})
	return c
}

// legacyDynamic serves objs as a Tinkerbell before v0.28 does: v1alpha1 only.
func legacyDynamic(objs ...runtime.Object) dynamic.Interface {
	return notServed(newFakeDynamic(objs...), "v1alpha2")
}

func quiesce(t *testing.T, c dynamic.Interface, timeout time.Duration) error {
	t.Helper()
	q := &TinkerbellQuiescer{clientFor: func(string) (dynamic.Interface, error) { return c, nil }}
	return q.WaitForQuiescence(
		context.Background(),
		&Cluster{Name: "b", KubeconfigPath: "/x"},
		"tinkerbell",
		WaitOptions{Timeout: timeout, PollInterval: time.Millisecond},
	)
}

// Tinkerbell v0.29: a Workflow has finished when its Succeeded condition is
// True or False (TimedOut, BootFailed, RenderFailed, ActionFailed).
func TestTinkerbellQuiescer_V1alpha2IdleWhenEveryWorkflowFinished(t *testing.T) {
	c := fakeDynamic(
		workflowV2("done", "True", "Succeeded"),
		workflowV2("timed-out", "False", "TimedOut"),
	)
	if err := quiesce(t, c, time.Second); err != nil {
		t.Fatalf("finished v1alpha2 workflows must count as idle: %v", err)
	}
}

// A v1alpha2 Workflow that is Pending or Running, or not reconciled yet,
// still has an agent to serve: the handover waits for it.
func TestTinkerbellQuiescer_V1alpha2WaitsForUnfinishedWorkflows(t *testing.T) {
	c := fakeDynamic(
		workflowV2("imaging", "Unknown", "Running"),
		workflowV2("queued", "Unknown", "Pending"),
		workflowV2("new", "", ""),
		workflowV2("done", "True", "Succeeded"),
	)
	err := quiesce(t, c, 20*time.Millisecond)
	for _, name := range []string{"imaging", "queued", "new"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("unfinished workflow %s must block and be named, got %v", name, err)
		}
	}
	if err != nil && strings.Contains(err.Error(), "done") {
		t.Errorf("a finished workflow is named: %v", err)
	}
	if !errors.Is(err, ErrWaitTimeout) {
		t.Errorf("err = %v: running out of time is a timeout, not a failure", err)
	}
}

func TestTinkerbellQuiescer_LegacyIdleWhenNoActiveWorkflows(t *testing.T) {
	q := &TinkerbellQuiescer{clientFor: func(string) (dynamic.Interface, error) {
		return legacyDynamic(
			workflow("done", "SUCCESS"),
			workflow("failed", "STATE_FAILED"),
			workflow("new", ""),
		), nil
	}}
	err := q.WaitForQuiescence(
		context.Background(),
		&Cluster{Name: "b", KubeconfigPath: "/x"},
		"tinkerbell",
		WaitOptions{Timeout: time.Second, PollInterval: time.Millisecond},
	)
	if err != nil {
		t.Fatalf("finished workflows must count as idle: %v", err)
	}
}

func TestTinkerbellQuiescer_LegacyWaitsForRunningWorkflows(t *testing.T) {
	q := &TinkerbellQuiescer{clientFor: func(string) (dynamic.Interface, error) {
		return legacyDynamic(
			workflow("imaging", "running"),
			workflow("queued", "STATE_PENDING"),
		), nil
	}}
	err := q.WaitForQuiescence(
		context.Background(),
		&Cluster{Name: "b", KubeconfigPath: "/x"},
		"tinkerbell",
		WaitOptions{Timeout: 20 * time.Millisecond, PollInterval: time.Millisecond},
	)
	if err == nil || !strings.Contains(err.Error(), "imaging") ||
		!strings.Contains(err.Error(), "queued") {
		t.Fatalf("running workflows must block and be named, got %v", err)
	}
	if !errors.Is(err, ErrWaitTimeout) {
		t.Errorf("err = %v: running out of time is a timeout, not a failure", err)
	}
}

func TestTinkerbellQuiescer_NoWorkflowCRDIsIdle(t *testing.T) {
	// A cluster without Tinkerbell answers the list of either version with
	// NotFound.
	c := newFakeDynamic()
	notServed(notServed(c, "v1alpha2"), "v1alpha1")
	if err := quiesce(t, c, time.Second); err != nil {
		t.Fatalf("a cluster without the Workflow CRD is idle: %v", err)
	}
}
