// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// `last_operation` is what the last apply of a resource did: the action, how
// it ended, when, and what it waited for, failed on and did along the way.
// Create and Update start an applyOperation, which carries a capi.Operation
// in the context for the engine to record into, and convert it to the
// attribute when they finish. It has no plan modifier: every planned create
// or update shows it as one unknown block. Read copies it from state, an
// import leaves it null, and a failed update writes it, alone, into the
// prior state, so the failure is in state while every configured attribute
// keeps its prior value and the next plan still shows the pending change.

// Actions an apply records.
const (
	operationCreate = "create"
	operationUpdate = "update"
	// operationAdopt is the first update after an import (takeover).
	operationAdopt = "adopt"
	// operationResume is a capi_cluster update that continues a create that
	// stopped at a phase.
	operationResume = "resume"
)

// Outcomes an apply records.
const (
	outcomeSucceeded = "succeeded"
	outcomeFailed    = "failed"
	// outcomeResumable is a capi_cluster create that stopped at a phase and
	// is kept for the next apply to resume.
	outcomeResumable = "resumable"
)

// lastOperationAttribute is the `last_operation` attribute.
func lastOperationAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: "What the last create or update did: the `action`, how it ended (`outcome`), when, every wait it ran, what kept it from finishing (`failures`) and what it did along the way (`events`). Unknown in a plan that creates or updates the resource, unchanged by refresh, null after an import. A failed update records it, alone, into the prior state: every other attribute keeps its value and the next plan still shows the pending change. Lists keep the latest entries: up to 20 waits, 20 failures and 25 events, the first event saying how many were dropped.",
		Computed:            true,
		Attributes: map[string]schema.Attribute{
			"action": schema.StringAttribute{
				MarkdownDescription: "`create`, `update`, `adopt` (the first update after an import, which takes fields over from other field managers) or `resume` (`capi_cluster` continuing a create that stopped at a phase).",
				Computed:            true,
			},
			"outcome": schema.StringAttribute{
				MarkdownDescription: "`succeeded`, `failed`, or `resumable` (`capi_cluster`: stopped at a phase, kept for the next apply).",
				Computed:            true,
			},
			"started": schema.StringAttribute{
				MarkdownDescription: "When the apply started (RFC 3339).",
				Computed:            true,
			},
			"finished": schema.StringAttribute{
				MarkdownDescription: "When the apply finished (RFC 3339).",
				Computed:            true,
			},
			"duration": schema.StringAttribute{
				MarkdownDescription: "How long the apply took, as a Go duration.",
				Computed:            true,
			},
			"waits": schema.ListNestedAttribute{
				MarkdownDescription: "Every condition or readiness wait the apply ran, in order.",
				Computed:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"target": schema.StringAttribute{
							MarkdownDescription: "What was waited for (`MachineDeployment ns/name`).",
							Computed:            true,
						},
						"conditions": schema.ListAttribute{
							MarkdownDescription: "What had to hold: condition types, or a short phrase (`answers`).",
							ElementType:         types.StringType,
							Computed:            true,
						},
						"duration": schema.StringAttribute{
							MarkdownDescription: "How long the wait took, as a Go duration.",
							Computed:            true,
						},
						"outcome": schema.StringAttribute{
							MarkdownDescription: "`succeeded`, `timed_out` or `failed`.",
							Computed:            true,
						},
						"message": schema.StringAttribute{
							MarkdownDescription: "Why it did not succeed.",
							Computed:            true,
						},
					},
				},
			},
			"failures": schema.ListNestedAttribute{
				MarkdownDescription: "What kept the apply from finishing: a machine with its failing conditions, an object's condition a wait timed out on, the phase a cluster create stopped at, or the error itself.",
				Computed:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"object": schema.StringAttribute{
							MarkdownDescription: "The object (`Machine ns/name`).",
							Computed:            true,
						},
						"reason": schema.StringAttribute{
							MarkdownDescription: "A short reason (`Ready=False (NodeNotFound)`).",
							Computed:            true,
						},
						"message": schema.StringAttribute{
							MarkdownDescription: "The controller's or the error's message.",
							Computed:            true,
						},
					},
				},
			},
			"events": schema.ListNestedAttribute{
				MarkdownDescription: "What the apply did worth knowing, in order: fields taken over from other field managers, templates retired, providers installed or upgraded, pivot phases reached, media booted or ejected.",
				Computed:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"time": schema.StringAttribute{
							MarkdownDescription: "When (RFC 3339).",
							Computed:            true,
						},
						"type": schema.StringAttribute{
							MarkdownDescription: "`Normal` or `Warning`.",
							Computed:            true,
						},
						"reason": schema.StringAttribute{
							MarkdownDescription: "A short CamelCase reason (`TemplatesRetired`).",
							Computed:            true,
						},
						"message": schema.StringAttribute{
							MarkdownDescription: "What happened.",
							Computed:            true,
						},
					},
				},
			},
		},
	}
}

// lastOperationModel is `last_operation`.
type lastOperationModel struct {
	Action   types.String `tfsdk:"action"`
	Outcome  types.String `tfsdk:"outcome"`
	Started  types.String `tfsdk:"started"`
	Finished types.String `tfsdk:"finished"`
	Duration types.String `tfsdk:"duration"`
	Waits    types.List   `tfsdk:"waits"`
	Failures types.List   `tfsdk:"failures"`
	Events   types.List   `tfsdk:"events"`
}

type operationWaitModel struct {
	Target     types.String `tfsdk:"target"`
	Conditions types.List   `tfsdk:"conditions"`
	Duration   types.String `tfsdk:"duration"`
	Outcome    types.String `tfsdk:"outcome"`
	Message    types.String `tfsdk:"message"`
}

type operationFailureModel struct {
	Object  types.String `tfsdk:"object"`
	Reason  types.String `tfsdk:"reason"`
	Message types.String `tfsdk:"message"`
}

type operationEventModel struct {
	Time    types.String `tfsdk:"time"`
	Type    types.String `tfsdk:"type"`
	Reason  types.String `tfsdk:"reason"`
	Message types.String `tfsdk:"message"`
}

func operationWaitAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"target":     types.StringType,
		"conditions": types.ListType{ElemType: types.StringType},
		"duration":   types.StringType,
		"outcome":    types.StringType,
		"message":    types.StringType,
	}
}

func operationFailureAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"object":  types.StringType,
		"reason":  types.StringType,
		"message": types.StringType,
	}
}

func operationEventAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"time":    types.StringType,
		"type":    types.StringType,
		"reason":  types.StringType,
		"message": types.StringType,
	}
}

func lastOperationAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"action":   types.StringType,
		"outcome":  types.StringType,
		"started":  types.StringType,
		"finished": types.StringType,
		"duration": types.StringType,
		"waits": types.ListType{
			ElemType: types.ObjectType{AttrTypes: operationWaitAttrTypes()},
		},
		"failures": types.ListType{
			ElemType: types.ObjectType{AttrTypes: operationFailureAttrTypes()},
		},
		"events": types.ListType{
			ElemType: types.ObjectType{AttrTypes: operationEventAttrTypes()},
		},
	}
}

// lastOperationNull is `last_operation` before any apply (an import).
func lastOperationNull() types.Object {
	return types.ObjectNull(lastOperationAttrTypes())
}

// applyOperation is one Create or Update being recorded.
type applyOperation struct {
	rec    *capi.Operation
	action string
	// subject names the resource's object for failures taken from error
	// diagnostics (`MachineDeployment ns/name`).
	subject string
}

// startOperation starts recording an apply and returns the context the
// engine records through.
func startOperation(ctx context.Context, action string) (context.Context, *applyOperation) {
	rec := capi.NewOperation()
	return capi.WithOperation(ctx, rec), &applyOperation{rec: rec, action: action}
}

// updateAction is `adopt` for the first update after an import, else
// `update`.
func updateAction(takeOver *capi.TakeOverReport) string {
	if takeOver != nil {
		return operationAdopt
	}
	return operationUpdate
}

// value converts what was recorded to `last_operation`. An empty outcome is
// derived from diags (failed on an error, else succeeded). A failed apply
// that recorded no failure records its error diagnostics as failures of
// the subject.
func (o *applyOperation) value(
	ctx context.Context,
	outcome string,
	diags diag.Diagnostics,
) (types.Object, diag.Diagnostics) {
	if outcome == "" {
		outcome = outcomeSucceeded
		if diags.HasError() {
			outcome = outcomeFailed
		}
	}
	if outcome == outcomeFailed && !o.rec.HasFailures() {
		for _, d := range diags.Errors() {
			o.rec.Failure(o.subject, d.Summary(), d.Detail())
		}
	}
	rec := o.rec.Record()
	var out diag.Diagnostics

	waits := make([]operationWaitModel, 0, len(rec.Waits))
	for _, w := range rec.Waits {
		c := w.Conditions
		if c == nil {
			c = []string{}
		}
		conds, d := types.ListValueFrom(ctx, types.StringType, c)
		out.Append(d...)
		waits = append(waits, operationWaitModel{
			Target:     types.StringValue(w.Target),
			Conditions: conds,
			Duration:   types.StringValue(roundDuration(w.Duration)),
			Outcome:    types.StringValue(w.Outcome),
			Message:    stringOrNull(w.Message),
		})
	}
	failures := make([]operationFailureModel, 0, len(rec.Failures))
	for _, f := range rec.Failures {
		failures = append(failures, operationFailureModel{
			Object:  stringOrNull(f.Object),
			Reason:  stringOrNull(f.Reason),
			Message: stringOrNull(f.Message),
		})
	}
	events := make([]operationEventModel, 0, len(rec.Events))
	for _, e := range rec.Events {
		events = append(events, operationEventModel{
			Time:    types.StringValue(e.Time.UTC().Format(time.RFC3339)),
			Type:    types.StringValue(e.Type),
			Reason:  types.StringValue(e.Reason),
			Message: stringOrNull(e.Message),
		})
	}
	waitList, d := types.ListValueFrom(
		ctx,
		types.ObjectType{AttrTypes: operationWaitAttrTypes()},
		waits,
	)
	out.Append(d...)
	failureList, d := types.ListValueFrom(
		ctx,
		types.ObjectType{AttrTypes: operationFailureAttrTypes()},
		failures,
	)
	out.Append(d...)
	eventList, d := types.ListValueFrom(
		ctx,
		types.ObjectType{AttrTypes: operationEventAttrTypes()},
		events,
	)
	out.Append(d...)
	v, d := types.ObjectValueFrom(ctx, lastOperationAttrTypes(), lastOperationModel{
		Action:   types.StringValue(o.action),
		Outcome:  types.StringValue(outcome),
		Started:  types.StringValue(rec.Started.UTC().Format(time.RFC3339)),
		Finished: types.StringValue(rec.Finished.UTC().Format(time.RFC3339)),
		Duration: types.StringValue(roundDuration(rec.Finished.Sub(rec.Started))),
		Waits:    waitList,
		Failures: failureList,
		Events:   eventList,
	})
	out.Append(d...)
	if out.HasError() {
		return lastOperationNull(), out
	}
	return v, out
}

// finishFailedUpdate makes a failed update's response state the prior state
// with only `last_operation` replaced (outcome failed): the failure is in
// state, every configured attribute keeps its prior value, and the next plan
// still shows the change that did not apply. A successful update set its own
// state and is left alone. Deferred by every Update.
func (o *applyOperation) finishFailedUpdate(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	if !resp.Diagnostics.HasError() {
		return
	}
	resp.State.Raw = req.State.Raw.Copy()
	v, d := o.value(ctx, outcomeFailed, resp.Diagnostics)
	resp.Diagnostics.Append(d...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("last_operation"), v)...)
}

// roundDuration renders a duration to the millisecond.
func roundDuration(d time.Duration) string {
	return d.Round(time.Millisecond).String()
}
