// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// fakeClock advances by a second on every reading.
func fakeClock() func() time.Time {
	t := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	return func() time.Time {
		t = t.Add(time.Second)
		return t
	}
}

func TestOperation_NilRecordsNothing(t *testing.T) {
	ctx := context.Background()
	op := OperationFrom(ctx)
	if op != nil {
		t.Fatalf("OperationFrom without one = %v, want nil", op)
	}
	// None of these may panic.
	op.Event(EventNormal, "R", "m")
	op.Eventf(EventNormal, "R", "%s", "m")
	op.Failure("o", "r", "m")
	op.FailingConditions("o", nil, []string{"Ready"})
	op.StartWait("t", "c").Done(nil)
	if op.HasFailures() {
		t.Error("a nil operation has no failures")
	}
	if got := op.Record(); len(got.Events)+len(got.Waits)+len(got.Failures) != 0 {
		t.Errorf("Record = %+v, want empty", got)
	}
	rec := NewOperation()
	if OperationFrom(WithOperation(ctx, rec)) != rec {
		t.Error("WithOperation/OperationFrom do not round-trip")
	}
}

// The caps keep the latest entries, and the first event says how many of
// each were dropped.
func TestOperation_CapsKeepTheLatest(t *testing.T) {
	op := newOperation(fakeClock())
	for i := range 30 {
		op.Eventf(EventNormal, "Step", "event %d", i)
	}
	for i := range 23 {
		op.StartWait(fmt.Sprintf("wait %d", i), "Ready").Done(nil)
	}
	for i := range 21 {
		op.Failure(fmt.Sprintf("object %d", i), "Reason", "")
	}
	rec := op.Record()
	if len(rec.Events) != MaxOperationEvents {
		t.Fatalf("events = %d, want %d", len(rec.Events), MaxOperationEvents)
	}
	note := rec.Events[0]
	if note.Reason != "Truncated" ||
		note.Message != "6 earlier events, 3 earlier waits, 1 earlier failure not kept" {
		t.Errorf("note = %+v", note)
	}
	if got := rec.Events[1].Message; got != "event 6" {
		t.Errorf("oldest kept event = %q, want event 6", got)
	}
	if got := rec.Events[len(rec.Events)-1].Message; got != "event 29" {
		t.Errorf("latest event = %q, want event 29", got)
	}
	if len(rec.Waits) != MaxOperationWaits || rec.Waits[0].Target != "wait 3" {
		t.Errorf("waits = %d from %q, want %d from wait 3",
			len(rec.Waits), rec.Waits[0].Target, MaxOperationWaits)
	}
	if len(rec.Failures) != MaxOperationFailures || rec.Failures[0].Object != "object 1" {
		t.Errorf("failures = %d from %q", len(rec.Failures), rec.Failures[0].Object)
	}

	// Under the caps nothing is dropped and no note is added.
	small := newOperation(fakeClock())
	small.Event(EventWarning, "Once", "only")
	if got := small.Record().Events; len(got) != 1 || got[0].Reason != "Once" {
		t.Errorf("events = %+v", got)
	}
}

func TestOperation_MessagesAreShortAndOnOneLine(t *testing.T) {
	op := newOperation(fakeClock())
	long := strings.Repeat("machine not ready\n  ", 40)
	op.Failure("Machine ns/m-1", "Ready=False", long)
	got := op.Record().Failures[0].Message
	if strings.Contains(got, "\n") || strings.Contains(got, "  ") {
		t.Errorf("message not on one line: %q", got)
	}
	if n := utf8.RuneCountInString(got); n != MaxOperationMessage {
		t.Errorf("message is %d runes, want %d", n, MaxOperationMessage)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("a cut message ends in an ellipsis: %q", got)
	}
}

func TestOperation_WaitsAreTimed(t *testing.T) {
	op := newOperation(fakeClock())
	w := op.StartWait("Cluster ns/c", "Available")
	w.Done(MarkTimedOut(errors.New("Cluster ns/c did not reach [Available]")))
	got := op.Record().Waits[0]
	if got.Duration != time.Second || got.Outcome != WaitTimedOut ||
		got.Message != "Cluster ns/c did not reach [Available]" ||
		len(got.Conditions) != 1 || got.Conditions[0] != "Available" {
		t.Errorf("wait = %+v", got)
	}
}

func TestWaitOutcome(t *testing.T) {
	sentinel := errors.New("node did not answer")
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, WaitSucceeded},
		{context.DeadlineExceeded, WaitTimedOut},
		{fmt.Errorf("waiting: %w", context.DeadlineExceeded), WaitTimedOut},
		{MarkTimedOut(errors.New("x")), WaitTimedOut},
		{&CAPIError{Err: fmt.Errorf("%w: %w", ErrClusterNotReady, MarkTimedOut(errors.New("x")))}, WaitTimedOut},
		{fmt.Errorf("boot: %w", sentinel), WaitTimedOut},
		{errors.New("connection refused"), WaitFailed},
	} {
		if got := WaitOutcome(tc.err, sentinel); got != tc.want {
			t.Errorf("WaitOutcome(%v) = %s, want %s", tc.err, got, tc.want)
		}
	}
	marked := MarkTimedOut(fmt.Errorf("%w: late", ErrClusterNotReady))
	if !errors.Is(marked, ErrClusterNotReady) ||
		marked.Error() != ErrClusterNotReady.Error()+": late" {
		t.Errorf("MarkTimedOut changed the error: %v", marked)
	}
	if MarkTimedOut(nil) != nil {
		t.Error("MarkTimedOut(nil) must be nil")
	}
}

// A condition wait records itself, and a timeout records each named
// condition that is not True with the controller's reason and message.
func TestObjectClient_WaitForConditions_RecordsTheWait(t *testing.T) {
	md := testObject(gvkMD, "md-0", map[string]any{"replicas": int64(1)})
	md.Object["status"] = map[string]any{
		"conditions": []any{
			map[string]any{
				"type":    "Available",
				"status":  "False",
				"reason":  "ScalingUp",
				"message": "0 of 1 replicas",
			},
		},
	}
	client, _ := newFakeObjectClient(t, md)
	op := NewOperation()
	ctx := WithOperation(context.Background(), op)
	opts := WaitOptions{Timeout: 20 * time.Millisecond, PollInterval: 5 * time.Millisecond}
	err := client.WaitForConditions(
		ctx,
		gvkMD,
		"capi",
		"md-0",
		[]string{"Available", "MachinesUpToDate"},
		opts,
	)
	if !errors.Is(err, ErrWaitTimeout) || !errors.Is(err, ErrClusterNotReady) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	rec := op.Record()
	if len(rec.Waits) != 1 {
		t.Fatalf("waits = %+v", rec.Waits)
	}
	w := rec.Waits[0]
	if w.Target != "MachineDeployment capi/md-0" || w.Outcome != WaitTimedOut ||
		strings.Join(w.Conditions, ",") != "Available,MachinesUpToDate" {
		t.Errorf("wait = %+v", w)
	}
	if len(rec.Failures) != 2 {
		t.Fatalf("failures = %+v", rec.Failures)
	}
	if f := rec.Failures[0]; f.Object != "MachineDeployment capi/md-0" ||
		f.Reason != "Available=False (ScalingUp)" || f.Message != "0 of 1 replicas" {
		t.Errorf("failure = %+v", f)
	}
	if f := rec.Failures[1]; f.Reason != "MachinesUpToDate=absent" {
		t.Errorf("failure = %+v", f)
	}
}

// A pivot records every phase it reaches, its waits in order, and what it
// installed, removed and deleted.
func TestManager_CreateCluster_Pivot_RecordsTheOperation(t *testing.T) {
	mgr, _ := newPivotMocks()
	op := NewOperation()
	ctx := WithOperation(context.Background(), op)
	if _, err := mgr.CreateCluster(ctx, pivotOptions()); err != nil {
		t.Fatal(err)
	}
	rec := op.Record()
	var phases, reasons []string
	for _, e := range rec.Events {
		reasons = append(reasons, e.Reason)
		if e.Reason == "PhaseReached" {
			phases = append(phases, e.Message[strings.LastIndex(e.Message, " ")+1:])
		}
	}
	if got, want := strings.Join(phases, ","),
		"bootstrapping,initialized,control_plane_initialized,paused,handed_over,moved,pivoted,ready"; got != want {
		t.Errorf("phases = %s, want %s", got, want)
	}
	for _, want := range []string{
		"BootstrapReady",
		"ProvidersInstalled",
		"BootstrapAddonsRemoved",
		"BootstrapDeleted",
	} {
		if !strings.Contains(strings.Join(reasons, ","), want) {
			t.Errorf("no %s event in %v", want, reasons)
		}
	}
	var waits []string
	for _, w := range rec.Waits {
		if w.Outcome != WaitSucceeded {
			t.Errorf("wait %+v did not succeed", w)
		}
		waits = append(waits, w.Target+" "+strings.Join(w.Conditions, "+"))
	}
	want := []string{
		"Cluster tinkerbell/bm ControlPlaneInitialized",
		"machines of cluster tinkerbell/bm nodeRef",
		"provisioning on tinkerbell-bm-bootstrap idle",
		"addons of cluster tinkerbell/bm HelmReleaseProxy Ready",
		"Cluster tinkerbell/bm Available or Ready",
	}
	if strings.Join(waits, "\n") != strings.Join(want, "\n") {
		t.Errorf("waits:\n%s\nwant:\n%s", strings.Join(waits, "\n"), strings.Join(want, "\n"))
	}
}

// A failed wait is recorded with its outcome before the error returns.
func TestManager_CreateCluster_RecordsAFailedWait(t *testing.T) {
	mgr, pm := newPivotMocks()
	pm.quiescer.WaitFunc = func(context.Context, *Cluster, string, WaitOptions) error {
		return fmt.Errorf("workflows still running: %w", context.DeadlineExceeded)
	}
	op := NewOperation()
	if _, err := mgr.CreateCluster(
		WithOperation(context.Background(), op),
		pivotOptions(),
	); err == nil {
		t.Fatal("want the quiescence error")
	}
	waits := op.Record().Waits
	last := waits[len(waits)-1]
	if last.Target != "provisioning on tinkerbell-bm-bootstrap" || last.Outcome != WaitTimedOut ||
		!strings.Contains(last.Message, "workflows still running") {
		t.Errorf("last wait = %+v", last)
	}
}

// Retiring templates says which went and which are still in use.
func TestCollectRetiredTemplates_RecordsEvents(t *testing.T) {
	md := testObject(
		gvkMD,
		"md-0",
		map[string]any{"template": map[string]any{"spec": map[string]any{
			"infrastructureRef": map[string]any{
				"apiGroup": "infrastructure.cluster.x-k8s.io",
				"kind":     "TinkerbellMachineTemplate",
				"name":     "worker-old",
			},
		}}},
	)
	client, _ := newFakeObjectClient(t, md)
	catalog := NewKindCatalog(
		loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"),
	)
	op := NewOperation()
	ctx := WithOperation(context.Background(), op)
	if _, err := CollectRetiredTemplates(ctx, client, catalog, "capi", []RecordedTemplate{
		{
			Name:       "worker-old",
			APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1",
			Kind:       "TinkerbellMachineTemplate",
		},
		{
			Name:       "worker-older",
			APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1",
			Kind:       "TinkerbellMachineTemplate",
		},
	}); err != nil {
		t.Fatal(err)
	}
	events := op.Record().Events
	if len(events) != 2 ||
		events[0].Reason != "TemplatesRetired" ||
		!strings.Contains(events[0].Message, "TinkerbellMachineTemplate/worker-older") ||
		events[1].Reason != "TemplatesKept" ||
		!strings.Contains(events[1].Message, "TinkerbellMachineTemplate/worker-old") {
		t.Errorf("events = %+v", events)
	}
}
