// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// The six object resources (capi_object, capi_hardware,
// capi_machine_deployment, capi_machine_health_check, capi_helm_chart_proxy,
// capi_cluster_resource_set) share one Create/Update/Delete sequence; only
// what they apply differs. runCreate, runUpdate and runDelete hold the
// sequence, a resource's lifecycle names its parts, and the resource keeps
// an apply closure. The order matters and is the contract lifecycle_test.go
// pins: the operation starts before the timeout is read, so a timeout
// diagnostic is recorded; finishFailedUpdate is deferred before the apply;
// last_operation is set from the operation before State.Set;
// keepPlannedObservations runs after it; identity is set last.
// capi_cluster has its own path (phases, resume, ref, provider_secrets).

// lifecycle names the parts of one object resource the shared sequence
// needs.
type lifecycle[M any] struct {
	// subject names the resource's object for last_operation failures
	// (`MachineDeployment ns/name`).
	subject func(context.Context, *M) string
	// identity builds the resource identity (identity.go).
	identity func(context.Context, *M) any
	// observations are the attributes an update returns as planned
	// (observations.go).
	observations []string
	// timeouts is the model's timeouts attribute.
	timeouts func(*M) timeouts.Value
	// lastOperation is the model's last_operation attribute; nil for a
	// resource that keeps none (capi_node_pool: intent-only state).
	lastOperation func(*M) *types.Object
}

// runCreate decodes the plan, applies it within the create timeout and
// saves the state with its last_operation and identity. A failed apply
// saves nothing.
func runCreate[M any](
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
	lc lifecycle[M],
	apply func(ctx context.Context, data *M, diags *diag.Diagnostics),
) {
	var data M
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, op := startOperation(ctx, operationCreate)
	op.subject = lc.subject(ctx, &data)

	createTimeout, timeoutDiags := lc.timeouts(&data).Create(ctx, defaultTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	apply(ctx, &data, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if lc.lastOperation != nil {
		lo, d := op.value(ctx, "", resp.Diagnostics)
		resp.Diagnostics.Append(d...)
		*lc.lastOperation(&data) = lo
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(setIdentity(ctx, resp.Identity, lc.identity(ctx, &data))...)
}

// runUpdate decodes the plan, applies it within the update timeout (in
// take-over mode on the first update after an import, import_takeover.go)
// and saves the state with the planned observations, its last_operation and
// identity. A failed apply saves the prior state with last_operation alone
// replaced (finishFailedUpdate).
func runUpdate[M any](
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
	lc lifecycle[M],
	apply func(
		ctx context.Context,
		data *M,
		takeOver *capi.TakeOverReport,
		diags *diag.Diagnostics,
	),
) {
	var data M
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// An update of `timeouts` alone records them and applies nothing
	// (timeouts_only.go); an import's marker stays for the update that does.
	only, d := timeoutsOnlyUpdate(req.Plan, req.State)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	if only {
		resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
		resp.Diagnostics.Append(setIdentity(ctx, resp.Identity, lc.identity(ctx, &data))...)
		return
	}
	// The first update after an import takes the fields it applies over
	// from the managers that applied them before (import_takeover.go).
	takeOver, d := takeOverAfterImport(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, op := startOperation(ctx, updateAction(takeOver))
	op.subject = lc.subject(ctx, &data)
	if lc.lastOperation != nil {
		defer op.finishFailedUpdate(ctx, req, resp)
	} else {
		defer keepPriorStateOnError(req, resp)
	}

	updateTimeout, timeoutDiags := lc.timeouts(&data).Update(ctx, defaultTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()
	apply(ctx, &data, takeOver, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if takeOver != nil {
		addTakeOverWarning(ctx, &resp.Diagnostics, takeOver)
		resp.Diagnostics.Append(clearImportMarker(ctx, resp.Private)...)
	}
	if lc.lastOperation != nil {
		lo, d := op.value(ctx, "", resp.Diagnostics)
		resp.Diagnostics.Append(d...)
		*lc.lastOperation(&data) = lo
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	if lc.lastOperation != nil {
		resp.Diagnostics.Append(
			keepPlannedObservations(ctx, req.Plan, &resp.State, lc.observations...)...)
	}
	resp.Diagnostics.Append(setIdentity(ctx, resp.Identity, lc.identity(ctx, &data))...)
}

// runDelete decodes the state and runs del within the delete timeout. The
// framework removes the resource unless del errors.
func runDelete[M any](
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
	lc lifecycle[M],
	del func(ctx context.Context, data *M, diags *diag.Diagnostics),
) {
	var data M
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	deleteTimeout, timeoutDiags := lc.timeouts(&data).Delete(ctx, defaultTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()
	del(ctx, &data, &resp.Diagnostics)
}

// keepPriorStateOnError saves the prior state when an update failed, for a
// resource without last_operation.
func keepPriorStateOnError(req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if resp.Diagnostics.HasError() {
		resp.State.Raw = req.State.Raw.Copy()
	}
}
