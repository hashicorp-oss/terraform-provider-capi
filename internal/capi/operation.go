// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// An Operation records what one apply did: every wait it ran and how it
// ended, the failures it met (a machine's failing conditions, a phase that
// stopped a pivot) and the events worth keeping (fields taken over,
// templates retired, providers installed, pivot phases reached, media
// booted). The resource layer starts one per Create or Update, carries it in
// the context (WithOperation), and turns its Record into the resource's
// `last_operation`; the engine records through OperationFrom, whose nil
// result records nothing, so no signature changes for it.

// Caps on what an Operation keeps: the latest entries win, and a record that
// dropped any starts its events with a note saying how many.
const (
	MaxOperationWaits    = 20
	MaxOperationFailures = 20
	MaxOperationEvents   = 25
	// MaxOperationMessage bounds every recorded message, in runes.
	MaxOperationMessage = 300
)

// Wait outcomes.
const (
	WaitSucceeded = "succeeded"
	WaitTimedOut  = "timed_out"
	WaitFailed    = "failed"
)

// Event types, as Kubernetes names them.
const (
	EventNormal  = "Normal"
	EventWarning = "Warning"
)

// ErrWaitTimeout is what errors.Is finds in an error MarkTimedOut wrapped: a
// wait that ran out of time rather than one that failed.
var ErrWaitTimeout = errors.New("wait timed out")

// timedOutError keeps an error's message and chain and adds ErrWaitTimeout.
type timedOutError struct{ err error }

func (e *timedOutError) Error() string        { return e.err.Error() }
func (e *timedOutError) Unwrap() error        { return e.err }
func (e *timedOutError) Is(target error) bool { return target == ErrWaitTimeout }

// MarkTimedOut marks err as a wait that ran out of time, leaving its message
// unchanged. Nil stays nil.
func MarkTimedOut(err error) error {
	if err == nil {
		return nil
	}
	return &timedOutError{err: err}
}

// WaitOutcome classifies a wait's error: nil succeeded; the context's
// deadline, an error MarkTimedOut wrapped or one of timeouts (a package's
// own timeout sentinels) timed out; anything else failed.
func WaitOutcome(err error, timeouts ...error) string {
	switch {
	case err == nil:
		return WaitSucceeded
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, ErrWaitTimeout):
		return WaitTimedOut
	}
	for _, t := range timeouts {
		if errors.Is(err, t) {
			return WaitTimedOut
		}
	}
	return WaitFailed
}

// OperationWait is one wait an apply ran.
type OperationWait struct {
	// Target names what was waited for (`MachineDeployment ns/name`).
	Target string
	// Conditions are what had to hold (condition types, or a short phrase
	// such as `answers`).
	Conditions []string
	Duration   time.Duration
	Outcome    string
	Message    string
}

// OperationFailure is one thing that kept an apply from finishing.
type OperationFailure struct {
	Object, Reason, Message string
}

// OperationEvent is one thing an apply did worth reporting.
type OperationEvent struct {
	Time    time.Time
	Type    string
	Reason  string
	Message string
}

// OperationRecord is what an Operation recorded, capped, as of Record.
type OperationRecord struct {
	Started, Finished time.Time
	Waits             []OperationWait
	Failures          []OperationFailure
	Events            []OperationEvent
}

// Operation is a recorder for one apply. Its methods are safe on a nil
// Operation (they record nothing) and for concurrent use.
type Operation struct {
	mu       sync.Mutex
	now      func() time.Time
	started  time.Time
	waits    []OperationWait
	failures []OperationFailure
	events   []OperationEvent
	// dropped counts the entries the caps pushed out.
	droppedWaits, droppedFailures, droppedEvents int
}

// NewOperation starts recording now.
func NewOperation() *Operation {
	return newOperation(time.Now)
}

func newOperation(now func() time.Time) *Operation {
	return &Operation{now: now, started: now()}
}

type operationKey struct{}

// WithOperation returns ctx carrying op for the engine to record into.
func WithOperation(ctx context.Context, op *Operation) context.Context {
	return context.WithValue(ctx, operationKey{}, op)
}

// OperationFrom returns the Operation ctx carries, or nil (which records
// nothing).
func OperationFrom(ctx context.Context) *Operation {
	op, _ := ctx.Value(operationKey{}).(*Operation)
	return op
}

// Started is when the operation started.
func (o *Operation) Started() time.Time {
	if o == nil {
		return time.Time{}
	}
	return o.started
}

// Event records an event.
func (o *Operation) Event(typ, reason, message string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, OperationEvent{
		Time:    o.now(),
		Type:    typ,
		Reason:  reason,
		Message: shortMessage(message),
	})
	if len(o.events) > MaxOperationEvents {
		o.droppedEvents += len(o.events) - MaxOperationEvents
		o.events = o.events[len(o.events)-MaxOperationEvents:]
	}
}

// Eventf records an event with a formatted message.
func (o *Operation) Eventf(typ, reason, format string, args ...any) {
	if o == nil {
		return
	}
	o.Event(typ, reason, fmt.Sprintf(format, args...))
}

// Failure records a failure.
func (o *Operation) Failure(object, reason, message string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.failures = append(o.failures, OperationFailure{
		Object:  shortMessage(object),
		Reason:  shortMessage(reason),
		Message: shortMessage(message),
	})
	if len(o.failures) > MaxOperationFailures {
		o.droppedFailures += len(o.failures) - MaxOperationFailures
		o.failures = o.failures[len(o.failures)-MaxOperationFailures:]
	}
}

// HasFailures reports whether any failure was recorded.
func (o *Operation) HasFailures() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.failures) > 0 || o.droppedFailures > 0
}

// FailingConditions records, as failures of object, each of the named
// conditions that is not True on obj (absent ones included), with the
// controller's reason and message: what a wait timed out on.
func (o *Operation) FailingConditions(
	object string,
	obj *unstructured.Unstructured,
	conditions []string,
) {
	if o == nil {
		return
	}
	if obj == nil {
		o.Failure(object, "NotFound", "the object does not exist")
		return
	}
	byType := map[string]map[string]any{}
	raw, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range raw {
		if m, ok := c.(map[string]any); ok {
			typ, _, _ := unstructured.NestedString(m, "type")
			byType[typ] = m
		}
	}
	for _, want := range conditions {
		m, ok := byType[want]
		if !ok {
			o.Failure(object, want+"=absent", "")
			continue
		}
		status, _, _ := unstructured.NestedString(m, "status")
		if status == "True" {
			continue
		}
		reason, _, _ := unstructured.NestedString(m, "reason")
		message, _, _ := unstructured.NestedString(m, "message")
		r := want + "=" + status
		if reason != "" {
			r += " (" + reason + ")"
		}
		o.Failure(object, r, message)
	}
}

// PendingWait is a wait being timed; Done records it. Its methods are safe
// on nil.
type PendingWait struct {
	op         *Operation
	target     string
	conditions []string
	start      time.Time
}

// StartWait starts timing a wait for conditions on target.
func (o *Operation) StartWait(target string, conditions ...string) *PendingWait {
	if o == nil {
		return nil
	}
	return &PendingWait{
		op:         o,
		target:     target,
		conditions: append([]string(nil), conditions...),
		start:      o.now(),
	}
}

// Done records the wait with the outcome WaitOutcome(err, timeouts...) and
// err's message.
func (w *PendingWait) Done(err error, timeouts ...error) {
	if w == nil {
		return
	}
	message := ""
	if err != nil {
		message = err.Error()
	}
	w.finish(WaitOutcome(err, timeouts...), message)
}

func (w *PendingWait) finish(outcome, message string) {
	o := w.op
	o.mu.Lock()
	defer o.mu.Unlock()
	o.waits = append(o.waits, OperationWait{
		Target:     shortMessage(w.target),
		Conditions: w.conditions,
		Duration:   o.now().Sub(w.start),
		Outcome:    outcome,
		Message:    shortMessage(message),
	})
	if len(o.waits) > MaxOperationWaits {
		o.droppedWaits += len(o.waits) - MaxOperationWaits
		o.waits = o.waits[len(o.waits)-MaxOperationWaits:]
	}
}

// Record returns what was recorded, finished now. When the caps dropped
// anything, the first event says how much, and the events keep the latest
// MaxOperationEvents-1 besides it.
func (o *Operation) Record() OperationRecord {
	if o == nil {
		return OperationRecord{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	rec := OperationRecord{
		Started:  o.started,
		Finished: o.now(),
		Waits:    append([]OperationWait(nil), o.waits...),
		Failures: append([]OperationFailure(nil), o.failures...),
		Events:   append([]OperationEvent(nil), o.events...),
	}
	droppedEvents := o.droppedEvents
	var parts []string
	if o.droppedWaits > 0 || o.droppedFailures > 0 || droppedEvents > 0 {
		if len(rec.Events) >= MaxOperationEvents {
			drop := len(rec.Events) - (MaxOperationEvents - 1)
			droppedEvents += drop
			rec.Events = rec.Events[drop:]
		}
		for _, d := range []struct {
			n    int
			what string
		}{
			{droppedEvents, "event"},
			{o.droppedWaits, "wait"},
			{o.droppedFailures, "failure"},
		} {
			if d.n == 1 {
				parts = append(parts, "1 earlier "+d.what)
			} else if d.n > 1 {
				parts = append(parts, fmt.Sprintf("%d earlier %ss", d.n, d.what))
			}
		}
		note := OperationEvent{
			Time:    o.started,
			Type:    EventNormal,
			Reason:  "Truncated",
			Message: strings.Join(parts, ", ") + " not kept",
		}
		rec.Events = append([]OperationEvent{note}, rec.Events...)
	}
	return rec
}

// providerList renders provider keys as `type/name, ...` for an event.
func providerList(keys []ProviderKey) string {
	names := make([]string, 0, len(keys))
	for _, k := range keys {
		names = append(names, string(k.Type)+"/"+k.Name)
	}
	return strings.Join(names, ", ")
}

// ObjectKey is `namespace/name`, or `name` for a cluster-scoped object.
func ObjectKey(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "/" + name
}

// shortMessage puts s on one line and cuts it to MaxOperationMessage runes.
func shortMessage(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= MaxOperationMessage {
		return s
	}
	return string(r[:MaxOperationMessage-1]) + "…"
}
