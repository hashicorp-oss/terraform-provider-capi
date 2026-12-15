// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/addons"
)

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ resource.Resource                   = &clusterResource{}
	_ resource.ResourceWithIdentity       = &clusterResource{}
	_ resource.ResourceWithImportState    = &clusterResource{}
	_ resource.ResourceWithUpgradeState   = &clusterResource{}
	_ resource.ResourceWithModifyPlan     = &clusterResource{}
	_ resource.ResourceWithValidateConfig = &clusterResource{}
)

func NewClusterResource() resource.Resource {
	return &clusterResource{}
}

// clusterResource defines the resource implementation.
type clusterResource struct {
	pd      *providerData
	manager *capi.Manager
	// installer reads which providers an existing management cluster
	// already runs, so they are adopted rather than owned.
	installer providerInstaller
}

func (r *clusterResource) Metadata(
	ctx context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_cluster"
}

// IdentitySchema implements [resource.ResourceWithIdentity].
func (r *clusterResource) IdentitySchema(
	_ context.Context,
	_ resource.IdentitySchemaRequest,
	resp *resource.IdentitySchemaResponse,
) {
	resp.IdentitySchema = namespacedIdentitySchema()
}

func (r *clusterResource) Configure(
	ctx context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	if req.ProviderData == nil {
		return
	}

	pd, ok := req.ProviderData.(*providerData)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf("Expected *providerData, got: %T.", req.ProviderData),
		)
		return
	}

	r.pd = pd
	r.manager = newClusterManager()
}

// newClusterManager builds the manager a configured capi_cluster runs on; a
// variable so tests can run the resource through the provider server on a
// stubbed one.
var newClusterManager = func() *capi.Manager {
	logger := newEngineLogger()
	return capi.NewManager(
		capi.WithLogger(logger),
		capi.WithAddonInstaller(addons.NewInstaller(logger)),
	)
}

// --- plan-time rules ---

// ModifyPlan turns a create that did not finish into a planned update so
// the next apply resumes it, refuses what deletion protection forbids, and
// stops a plan at once when the run would need a kind bootstrap cluster that
// lives on another machine (resume or destroy alike).
func (r *clusterResource) ModifyPlan(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if req.State.Raw.IsNull() {
		return
	}
	_, st6, d := getV6(ctx, req.State.Get)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	state := *st6
	cp, d := loadCheckpoint(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	mgmt, _ := extractManagement(ctx, &state)
	selfManaged := mgmt != nil && mgmt.SelfManaged.ValueBool()
	status := extractStatus(ctx, &state)
	name := state.Name.ValueString()

	if req.Plan.Raw.IsNull() {
		refusal, d := deletionRefusal(ctx, &state, req.Private, "destroy", nil)
		resp.Diagnostics.Append(d...)
		if refusal != "" {
			resp.Diagnostics.AddError("Cluster is protected", refusal)
			return
		}
		// Destroy: an unfinished create is torn down through its bootstrap
		// cluster, an interrupted deletion continues on the one it moved to.
		if !selfManaged {
			return
		}
		if !onItself(status, cp) {
			if err := foreignKind(
				cp.Bootstrap,
				fmt.Sprintf("The unfinished create of cluster %s", name),
			); err != nil {
				resp.Diagnostics.AddError("Bootstrap cluster on another machine", err.Error())
			}
			return
		}
		dcp, d := loadDeleteCheckpoint(ctx, req.Private)
		resp.Diagnostics.Append(d...)
		if err := foreignKind(
			dcp.MovedTo,
			fmt.Sprintf("The interrupted deletion of cluster %s", name),
		); err != nil {
			resp.Diagnostics.AddError("Bootstrap cluster on another machine", err.Error())
		}
		return
	}

	// An input written with other types than the state records it with is
	// no change (plan_content.go).
	keepPriorContent(ctx, req, resp)
	_, pl6, d := getV6(ctx, resp.Plan.Get)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan := *pl6
	if refusal := installerChangeRefusal(ctx, &state, &plan); refusal != "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("providers").AtName("installer"),
			"Provider installer cannot change",
			refusal,
		)
		return
	}
	// An update is planned already (the configuration changed): phase,
	// endpoint and CA certificate carry over unless this update sets them.
	updating := !req.Plan.Raw.Equal(req.State.Raw)
	warnObjects := false
	defer func() {
		if resp.Diagnostics.HasError() {
			return
		}
		// A finished cluster whose `timeouts` alone changed plans nothing
		// else (timeouts_only.go); Update records them (tuningOnlyUpdate).
		if imported, _ := importPending(ctx, req.Private); !imported && status != nil &&
			status.Phase.ValueString() == string(capi.PhaseReady) {
			kept, only, err := timeoutsOnlyPlan(resp.Plan.Raw, req.State.Raw, req.Config.Raw)
			if err != nil {
				resp.Diagnostics.AddError("Comparing the plan with the state", err.Error())
				return
			}
			if only {
				resp.Plan.Raw = kept
				return
			}
		}
		// An update of a ready cluster also says what it changes that the
		// plan cannot show (cluster_plan_warnings.go).
		if warnObjects {
			resp.Diagnostics.Append(r.planWarnings(ctx, req, resp.Plan, &state, cp)...)
		}
	}()
	if updating && (status == nil || status.Phase.ValueString() == "") {
		// No phase recorded: the run sets it.
		resp.Diagnostics.Append(planRunOutputsUnknown(ctx, &resp.Plan)...)
	}
	replacing, d := plannedReplacements(ctx, req)
	resp.Diagnostics.Append(d...)
	replacing = append(replacing, resp.RequiresReplace...)
	if len(replacing) > 0 {
		refusal, d := deletionRefusal(ctx, &state, req.Private, "replace", replacing)
		resp.Diagnostics.Append(d...)
		if refusal != "" {
			resp.Diagnostics.AddError("Cluster is protected", refusal)
			return
		}
	} else if updating {
		warnObjects = status != nil && status.Phase.ValueString() == string(capi.PhaseReady)
		if changed := changedControlPlaneInputs(ctx, req); len(changed) > 0 {
			resp.Diagnostics.AddWarning(
				"Control-plane machines may be replaced",
				controlPlaneRolloutWarning(
					capi.ObjectKey(state.Namespace.ValueString(), name),
					changed,
				),
			)
		}
	}
	resp.Diagnostics.Append(
		resp.Plan.SetAttribute(ctx, path.Root("ref"), plannedRef(ctx, &state, &plan))...)
	if pm, _ := extractManagement(ctx, &plan); pm != nil && !pm.SelfManaged.IsUnknown() &&
		!pm.SelfManaged.ValueBool() {
		_, _, warnings, d := externalProviderPlan(ctx, &state, &plan)
		resp.Diagnostics.Append(d...)
		for _, w := range warnings {
			resp.Diagnostics.AddWarning("Provider left installed", w)
		}
	}
	if status != nil && !status.Phase.IsNull() &&
		status.Phase.ValueString() != string(capi.PhaseReady) {
		where := "This apply continues from there."
		if msg := cp.LastError; msg != "" {
			where = msg + ". " + where
		}
		if cp.Done(capi.StepMoved) && !pivotComplete(status) {
			where = "Management already moved to the cluster; this apply continues there."
		}
		// A replacement starts over instead of resuming.
		if len(replacing) == 0 {
			resp.Diagnostics.AddWarning(
				"Resuming cluster creation",
				fmt.Sprintf(
					"The last create of cluster %s stopped at phase %s.%s %s",
					name,
					status.Phase.ValueString(),
					resumeSummary(cp, time.Now()),
					where,
				),
			)
		}
		resp.Diagnostics.Append(planRunOutputsUnknown(ctx, &resp.Plan)...)
		// A CoreOS PKI kept for the resume gives way to the root credential
		// once the pivot finishes.
		if secrets, _ := providerSecretsFromDynamic(ctx, state.ProviderSecrets); selfManaged &&
			len(bootstrapSecrets(secrets)) > 0 {
			resp.Diagnostics.Append(
				resp.Plan.SetAttribute(
					ctx,
					path.Root("provider_secrets"),
					types.DynamicUnknown(),
				)...)
		}
		if selfManaged && !onItself(status, cp) {
			if err := foreignKind(
				cp.Bootstrap,
				fmt.Sprintf("The unfinished create of cluster %s", name),
			); err != nil {
				resp.Diagnostics.AddError("Bootstrap cluster on another machine", err.Error())
			}
		}
	}
}

// planRunOutputsUnknown plans what a run sets (phase, endpoint,
// ca_certificate) unknown.
func planRunOutputsUnknown(ctx context.Context, plan *tfsdk.Plan) diag.Diagnostics {
	var diags diag.Diagnostics
	for _, name := range []string{"phase", "endpoint", "ca_certificate"} {
		diags.Append(plan.SetAttribute(ctx, path.Root(name), types.StringUnknown())...)
	}
	return diags
}

// --- CRUD ---

func (r *clusterResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	planned, d6, d := getV6(ctx, req.Plan.Get)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	data := *d6
	ctx = engineContext(ctx, "capi_cluster", data.Namespace.ValueString(), data.Name.ValueString())

	createTimeout, timeoutDiags := data.Timeouts.Create(ctx, defaultClusterCreateTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()

	r.validateLifecycleConfig(ctx, &data, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "Creating CAPI cluster", map[string]any{"name": data.Name.ValueString()})

	// Seed any persisted provider secrets (none on a fresh create; present
	// when a tainted resource is recreated) so the bootstrapper can recognize
	// a node it already owns.
	seedSecrets, d := providerSecretsFromDynamic(ctx, data.ProviderSecrets)
	resp.Diagnostics.Append(d...)
	cp := &capi.Checkpoint{}
	if mgmt, _ := extractManagement(ctx, &data); mgmt == nil || !mgmt.SelfManaged.ValueBool() {
		resp.Diagnostics.Append(r.adoptProviders(ctx, &data, nil, resp.Private)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	rec := &templateRecord{Current: map[string]capi.RecordedTemplate{}}
	passwords, d := configPasswords(ctx, req.Config, nil)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	stack := &stackRun{plan: planned, passwords: passwords}
	r.run(ctx, &data, nil, seedSecrets, cp, rec, nil, stack, &resp.Diagnostics)
	resp.Diagnostics.Append(saveTemplateRecord(ctx, resp.Private, rec)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(saveCheckpoint(ctx, resp.Private, keptCheckpoint(cp))...)
	resp.Diagnostics.Append(setRef(ctx, &data)...)
	resp.Diagnostics.Append(setV7(ctx, &resp.State, planned, &data)...)
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, namespacedIdentity(data.Namespace, data.Name))...)
}

// clusterSubject names a cluster for its last_operation.
func clusterSubject(data *clusterV6Model) string {
	return "Cluster " + capi.ObjectKey(data.Namespace.ValueString(), data.Name.ValueString())
}

// stoppedAtPhase reports a status whose create stopped at a phase short of
// ready, kept for the next apply to resume.
func stoppedAtPhase(st *statusModel) bool {
	return st != nil && !st.Phase.IsNull() && !st.Phase.IsUnknown() &&
		st.Phase.ValueString() != "" && st.Phase.ValueString() != string(capi.PhaseReady)
}

func (r *clusterResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	planned, p6, d := getV6(ctx, req.Plan.Get)
	resp.Diagnostics.Append(d...)
	prior, s6, d := getV6(ctx, req.State.Get)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan, state := *p6, *s6
	plannedStatus := plan.Status
	ctx = engineContext(ctx, "capi_cluster", plan.Namespace.ValueString(), plan.Name.ValueString())
	// A failed update keeps the prior state: the private state records the
	// progress a resume needs.
	defer func() {
		if resp.Diagnostics.HasError() {
			resp.State.Raw = req.State.Raw
		}
	}()
	imported, d := importPending(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}

	updateTimeout, timeoutDiags := plan.Timeouts.Update(ctx, defaultClusterUpdateTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()

	// An imported self-hosted cluster (providers left to Cluster API
	// Operator) or a finished create installs no providers.
	r.validateLifecycleConfigFor(ctx, &plan, bootstrapAhead(ctx, &state), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	seedSecrets, d := providerSecretsFromDynamic(ctx, state.ProviderSecrets)
	resp.Diagnostics.Append(d...)
	cp, d := loadCheckpoint(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The first update after an import applies nothing that would re-point
	// the live Cluster at other objects, and takes the cluster's fields over
	// from the managers that applied it before (import_takeover.go).
	var takeOver *capi.TakeOverReport
	if imported {
		takeOver = &capi.TakeOverReport{}
		rec, d := loadTemplateRecord(ctx, req.Private)
		resp.Diagnostics.Append(d...)
		resp.Diagnostics.Append(
			r.adoptImported(ctx, &plan, &state, planned, prior, cp, rec.Current, takeOver)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	if mgmt, _ := extractManagement(ctx, &plan); mgmt == nil || !mgmt.SelfManaged.ValueBool() {
		resp.Diagnostics.Append(r.adoptProviders(ctx, &plan, &state, resp.Private)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	rec, d := loadTemplateRecord(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	tuning, d := tuningOnlyUpdate(ctx, req, &state, imported)
	resp.Diagnostics.Append(d...)
	if tuning {
		capi.OperationFrom(ctx).Eventf(
			capi.EventNormal,
			"NothingApplied",
			"only management.bootstrap or timeouts changed: recorded, nothing applied",
		)
	} else {
		machines, d := controlPlaneMachinesMap(ctx, prior)
		resp.Diagnostics.Append(d...)
		passwords, d := configPasswords(ctx, req.Config, &machines)
		resp.Diagnostics.Append(d...)
		if resp.Diagnostics.HasError() {
			return
		}
		stack := &stackRun{plan: planned, prior: prior, passwords: passwords}
		r.run(ctx, &plan, &state, seedSecrets, cp, rec, takeOver, stack, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(saveTemplateRecord(ctx, resp.Private, rec)...)
	// Recorded whatever the outcome: a failed run's progress is what the
	// next one resumes from.
	resp.Diagnostics.Append(saveCheckpoint(ctx, resp.Private, keptCheckpoint(cp))...)
	if resp.Diagnostics.HasError() {
		return
	}
	if imported {
		addTakeOverWarning(ctx, &resp.Diagnostics, takeOver)
		resp.Diagnostics.Append(clearImportMarker(ctx, resp.Private)...)
	}
	// run always sets provider_secrets; a null it set (a CoreOS PKI dropped
	// after the pivot) stays null.
	if plan.ProviderSecrets.IsUnknown() {
		plan.ProviderSecrets = state.ProviderSecrets
	}
	// What the plan carried over is returned as planned (Read refreshes
	// it), and the ref is derived from that.
	if !planned.Phase.IsUnknown() {
		plan.Status = plannedStatus
	}
	resp.Diagnostics.Append(setRef(ctx, &plan)...)
	resp.Diagnostics.Append(setV7(ctx, &resp.State, planned, &plan)...)
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, namespacedIdentity(plan.Namespace, plan.Name))...)
}

// run is the create workflow and the update that follows it: against the
// management cluster `management` names for an ordinary cluster; through a
// bootstrap cluster for a self-managed one that has not pivoted yet
// (a fresh create, or one being resumed); against the cluster itself once
// it has. state is nil on create.
func (r *clusterResource) run(
	ctx context.Context,
	data, state *clusterV6Model,
	seedSecrets map[string]string,
	cp *capi.Checkpoint,
	rec *templateRecord,
	takeOver *capi.TakeOverReport,
	stack *stackRun,
	diags *diag.Diagnostics,
) {
	opts, d := buildCreateOptions(ctx, data)
	diags.Append(d...)
	if opts != nil && stack != nil && !diags.HasError() {
		diags.Append(applyStackOptions(ctx, opts, stack.plan, stack.prior, stack.passwords)...)
	}
	if opts != nil {
		opts.Recorded = rec.Current
		opts.RecordedKinds = rec.Kinds
		opts.TakeOver = takeOver
	}
	if diags.HasError() {
		return
	}
	opts.ProviderSecrets = seedSecrets
	if state != nil {
		previous, d := previousManagementManifests(
			ctx,
			state,
			pivotComplete(extractStatus(ctx, state)) || cp.Done(capi.StepMoved),
		)
		diags.Append(d...)
		opts.PreviousManagementManifests = previous
	}

	mgmt, _ := extractManagement(ctx, data)
	selfManaged := mgmt != nil && mgmt.SelfManaged.ValueBool()
	var prevStatus *statusModel
	if state != nil {
		prevStatus = extractStatus(ctx, state)
	}
	// complete: the cluster manages itself (or never pivots); a resume
	// that only has the pivot's tail left goes through the manager, which
	// finishes it on the cluster.
	complete := state != nil && pivotComplete(prevStatus)
	resuming := state != nil && !complete
	onFailure := bootstrapOnFailure(ctx, data)
	bootstrapKind := bootstrapType(ctx, data)
	if bootstrapKind == "" {
		bootstrapKind = "kind" // management.bootstrap left out
	}

	var cleanup func()
	switch {
	case !selfManaged:
		// The management cluster `management` names.
		conn, done, err := r.externalConnection(ctx, data)
		if err != nil {
			diags.AddAttributeError(
				path.Root("management"),
				"Management cluster connection",
				err.Error(),
			)
			return
		}
		cleanup = done
		opts.ManagementKubeconfig = conn.KubeconfigPath
		skip, upgrade, _, d := externalProviderPlan(ctx, state, data)
		diags.Append(d...)
		opts.SkipInit = skip
		opts.UpgradeProviders = upgrade
		opts.RemovedProviders = capi.ProviderSet{}
		opts.InitNoDefaults = true
		opts.SelfManaged = false
		opts.ProviderInstaller = providerInstallerKind(ctx, data)
	case complete:
		// The cluster manages itself: reach it through the credential the
		// pivot captured, and converge its providers on management.providers.
		kubeconfig, done, err := r.selfKubeconfig(ctx, state, cp)
		if err != nil {
			diags.AddError("Cluster connection", err.Error())
			return
		}
		cleanup = done
		opts.ManagementKubeconfig = kubeconfig
		opts.SelfManaged = false
		upgrade, removed, added, d := providerChanges(ctx, state, data)
		diags.Append(d...)
		opts.UpgradeProviders = upgrade
		opts.RemovedProviders = removed
		opts.SkipInit = !added && len(upgrade) == 0 && removed.Empty()
		opts.ProviderInstaller = providerInstallerKind(ctx, data)
	default:
		// A fresh self-managed create, or one resumed from the bootstrap
		// cluster the last run left in place (or, after the move, from the
		// cluster itself): the manager skips what the checkpoint records.
		what := fmt.Sprintf("The unfinished create of cluster %s", data.Name.ValueString())
		if err := foreignKind(cp.Bootstrap, what); err != nil {
			if !cp.Done(capi.StepMoved) {
				diags.AddError("Bootstrap cluster on another machine", err.Error())
				return
			}
			// After the move the bootstrap holds nothing: finish here and
			// leave the kind cluster to the machine it runs on.
			if !cp.Done(capi.StepBootstrapDeleted) {
				cp.Mark(capi.StepBootstrapDeleted)
				diags.AddWarning(
					"Bootstrap cluster left behind",
					fmt.Sprintf(
						"Kind cluster %s on host %s holds nothing since the move and is not deleted from here; delete it there with `kind delete cluster --name %s`.",
						cp.Bootstrap.Name,
						cp.Bootstrap.Host,
						cp.Bootstrap.Name,
					),
				)
			}
		}
		opts.ManagementKubeconfig = ""
		opts.SelfManaged = true
		opts.KeepBootstrapOnFailure = onFailure == onFailureResume
		opts.Checkpoint = cp
		startAttempt(cp, time.Now())
	}
	if cleanup != nil {
		defer cleanup()
	}

	var phase capi.Phase
	opts.OnPhase = func(p capi.Phase) { phase = p }

	mgr, d := r.managerFor(ctx, data)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	result, err := mgr.CreateCluster(ctx, *opts)
	if err == nil && result != nil {
		rec.apply(result.Templates)
		rec.applyKinds(result.Kinds)
		rec.collect(ctx, opts.ManagementKubeconfig, data.Namespace.ValueString(), diags)
	}
	if opts.Checkpoint != nil {
		stampBootstrap(cp, bootstrapKind)
	}
	if err != nil {
		var pe *capi.PhaseError
		moved := cp.Done(capi.StepMoved)
		subject := clusterSubject(data)
		if errors.As(err, &pe) {
			capi.OperationFrom(ctx).Failure(
				subject,
				fmt.Sprintf("stopped at phase %s", pe.Phase),
				pe.Err.Error(),
			)
		} else {
			capi.OperationFrom(ctx).Failure(subject, "CreateClusterFailed", err.Error())
		}
		// Once management moved, a failure is always kept for the resume:
		// replacing the resource would provision the machines a second time
		// while the cluster already manages them.
		if selfManaged && !complete && (onFailure == onFailureResume || moved) &&
			errors.As(err, &pe) {
			cp.LastError = pe.Err.Error()
			// Keep what exists: the phase, the error and the bootstrap
			// cluster, so the next apply continues from here.
			data.Id = types.StringValue(data.Name.ValueString())
			r.ensureManagementComputed(ctx, data)
			r.ensureWaitComputed(ctx, data)
			diags.Append(
				setPartialStatus(ctx, data, pe, prevStatus, cp.Done(capi.StepBootstrapDeleted))...)
			secretsVal, sd := keptProviderSecrets(ctx, pe, state, data.ProviderSecrets)
			diags.Append(sd...)
			data.ProviderSecrets = secretsVal
			verb := "create"
			if resuming {
				verb = "resume"
			}
			diags.AddWarning(
				"Cluster creation incomplete",
				fmt.Sprintf(
					"Cluster %s stopped at phase %s during %s: %s. Nothing was torn down; the next apply resumes from this phase, and destroy tears down what exists.",
					data.Name.ValueString(),
					pe.Phase,
					verb,
					pe.Err,
				),
			)
			if onFailure != onFailureResume {
				diags.AddWarning(
					"Failure kept for resume",
					fmt.Sprintf(
						"management.bootstrap.on_failure is %q, but CAPI management of cluster %s already moved to the cluster itself: the failure is recorded for the next apply to resume instead of replacing the cluster, which would provision its machines a second time.",
						onFailure,
						data.Name.ValueString(),
					),
				)
			}
			return
		}
		cp.LastError = err.Error()
		title, verb := "Cluster Creation Error", "create"
		if state != nil {
			title, verb = "Cluster Update Error", "update"
		}
		diags.AddError(title, fmt.Sprintf("Failed to %s cluster: %s", verb, err))
		if pe != nil && pe.CleanupErr != nil {
			// Nothing is saved on this path, so the bootstrap that is still
			// running is recorded nowhere but here.
			diags.AddWarning(
				"Bootstrap cluster left running",
				fmt.Sprintf(
					"The bootstrap cluster of %s could not be removed after the failure: %s. "+
						"A kind cluster is deleted with `kind delete cluster --name <name>` on this machine; "+
						"a CoreOS or Kairos node is powered off by hand (the ISO it booted holds the cluster's CA keys). "+
						"The next apply reuses a kind cluster that still exists and boots a live node again.",
					data.Name.ValueString(),
					pe.CleanupErr,
				),
			)
		}
		return
	}
	secretsVal, hasRoot, d := finishedProviderSecrets(ctx, result, state, selfManaged)
	diags.Append(d...)
	if selfManaged {
		// Finished: drop the progress. Keep the kubeconfig the move recorded
		// only for a cluster whose providers keep no root credential, as its
		// one way back in.
		keep := ""
		if !hasRoot {
			keep = cp.WorkloadKubeconfig
		}
		*cp = capi.Checkpoint{WorkloadKubeconfig: keep}
	}

	data.Id = types.StringValue(data.Name.ValueString())
	r.ensureManagementComputed(ctx, data)
	r.ensureWaitComputed(ctx, data)
	if phase == "" {
		phase = capi.PhaseReady
	}
	diags.Append(setStatusWithFallback(ctx, data, result, prevStatus, capi.PhaseReady)...)
	if diags.HasError() {
		return
	}
	data.ProviderSecrets = secretsVal
	if selfManaged && opts.Stack != nil && opts.Stack.Stack != nil {
		r.ensureToken(ctx, data, cp, opts, diags)
	}
}

// ensureClusterToken creates or renews the scoped token of the cluster sc
// names on the cluster kubeconfig reaches (capi.ObjectClient.EnsureToken):
// a variable so tests reach no cluster.
var ensureClusterToken = func(
	ctx context.Context,
	kubeconfig string,
	s capi.Stack,
	sc capi.StackCluster,
) (string, error) {
	client, err := capi.NewObjectClient(
		&capi.Cluster{Name: sc.Name, KubeconfigPath: kubeconfig},
		capi.DefaultFieldManager,
	)
	if err != nil {
		return "", err
	}
	return client.EnsureToken(ctx, s, sc)
}

// ensureToken creates or renews the scoped token a self-hosted cluster's
// ref carries (design §7) on the cluster itself, after every apply that
// ran. A failure is a warning: the cluster stands, and the ref carries no
// token until an apply creates it.
func (r *clusterResource) ensureToken(
	ctx context.Context,
	data *clusterV6Model,
	cp *capi.Checkpoint,
	opts *capi.CreateClusterOptions,
	diags *diag.Diagnostics,
) {
	warn := func(err error) {
		diags.AddWarning("Cluster token not created", fmt.Sprintf(
			"The scoped token of cluster %s (Secret %s) could not be created: %s. Resources built from its ref cannot connect until an apply of capi_cluster creates it.",
			clusterSubject(data),
			capi.ObjectKey(
				data.Namespace.ValueString(),
				capi.TokenSecretName(data.Name.ValueString()),
			),
			err,
		))
	}
	kubeconfig, done, err := r.selfKubeconfig(ctx, data, cp)
	if err != nil {
		warn(err)
		return
	}
	if done != nil {
		defer done()
	}
	sc := capi.StackCluster{
		Name:              data.Name.ValueString(),
		Namespace:         data.Namespace.ValueString(),
		KubernetesVersion: opts.KubernetesVersion,
		Network:           opts.Network,
	}
	token, err := ensureClusterToken(ctx, kubeconfig, opts.Stack.Stack, sc)
	if err != nil {
		warn(err)
		return
	}
	data.Token = token
}

// keptProviderSecrets is provider_secrets after a create that stopped and
// is kept for the resume: what the run captured after the move, else the
// secrets the bootstrap node was started with (a CoreOS PKI, so the resume
// reaches the same node), else the state's, else the planned value (null
// when unknown).
func keptProviderSecrets(
	ctx context.Context,
	pe *capi.PhaseError,
	state *clusterV6Model,
	planned types.Dynamic,
) (types.Dynamic, diag.Diagnostics) {
	switch {
	case pe.Result != nil && len(pe.Result.ProviderSecrets) > 0:
		return providerSecretsToDynamic(ctx, pe.Result.ProviderSecrets)
	case pe.Bootstrap != nil && len(pe.Bootstrap.ProviderSecrets) > 0:
		return providerSecretsToDynamic(ctx, pe.Bootstrap.ProviderSecrets)
	case state != nil && !state.ProviderSecrets.IsUnknown():
		return state.ProviderSecrets, nil
	case planned.IsUnknown():
		return types.DynamicNull(), nil
	}
	return planned, nil
}

// finishedProviderSecrets is provider_secrets after a run that finished:
// the secrets the run captured, else the state's. A self-managed cluster
// keeps only its root credential: what a bootstrapper kept for its node (a
// CoreOS PKI) went with the node. hasRoot reports whether any secret is
// left.
func finishedProviderSecrets(
	ctx context.Context,
	result *capi.ClusterResult,
	state *clusterV6Model,
	selfManaged bool,
) (types.Dynamic, bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	keep := func(m map[string]string) map[string]string {
		if selfManaged {
			return rootSecrets(m)
		}
		return m
	}
	switch {
	case len(result.ProviderSecrets) > 0:
		m := keep(result.ProviderSecrets)
		v, d := providerSecretsToDynamic(ctx, m)
		diags.Append(d...)
		return v, len(m) > 0, diags
	case state != nil:
		m, d := providerSecretsFromDynamic(ctx, state.ProviderSecrets)
		diags.Append(d...)
		if selfManaged && len(bootstrapSecrets(m)) > 0 {
			m = rootSecrets(m)
			v, d := providerSecretsToDynamic(ctx, m)
			diags.Append(d...)
			return v, len(m) > 0, diags
		}
		// Unchanged: the state's value as it is.
		return state.ProviderSecrets, !state.ProviderSecrets.IsNull() &&
			!state.ProviderSecrets.IsUnknown(), diags
	default:
		return types.DynamicNull(), false, diags
	}
}

func (r *clusterResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	prior, d6, d := getV6(ctx, req.State.Get)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	data := *d6
	ctx = engineContext(ctx, "capi_cluster", data.Namespace.ValueString(), data.Name.ValueString())
	// The identity follows from the state, whatever the read finds.
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, namespacedIdentity(data.Namespace, data.Name))...)

	cp, d := loadCheckpoint(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	dcp, d := loadDeleteCheckpoint(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	mgmt, _ := extractManagement(ctx, &data)
	selfManaged := mgmt != nil && mgmt.SelfManaged.ValueBool()
	if !selfManaged && !hasManagementConnection(ctx, &data) {
		// State upgraded from schema 5 named its management cluster in the
		// provider block: nothing to read through until an apply records
		// the configured connection.
		resp.Diagnostics.AddWarning(
			"No management connection recorded",
			fmt.Sprintf(
				"No management connection recorded for cluster %s/%s; the next apply records the one in the configuration.",
				data.Namespace.ValueString(),
				data.Name.ValueString(),
			),
		)
		resp.Diagnostics.Append(setV7(ctx, &resp.State, prior, &data)...)
		return
	}
	subject := capi.ObjectKey(data.Namespace.ValueString(), data.Name.ValueString())
	prevStatus := extractStatus(ctx, &data)
	// A self-managed create that has not finished is driven by the plan
	// (ModifyPlan plans the resume): its objects are on a bootstrap cluster
	// that may be gone, on another machine or a live node, and a failure to
	// read them must not stop that plan. Everywhere else a management
	// cluster that cannot be reached or read is an error, as it is for every
	// dependent resource, never a silent "No changes".
	unfinishedCreate := selfManaged && !pivotComplete(prevStatus)
	keepState := func(warn bool, summary, detail string) {
		if warn {
			resp.Diagnostics.AddWarning(summary, detail)
		} else {
			resp.Diagnostics.AddError(summary, detail)
		}
		resp.Diagnostics.Append(setV7(ctx, &resp.State, prior, &data)...)
		resp.Diagnostics.Append(
			setIdentity(ctx, resp.Identity, namespacedIdentity(data.Namespace, data.Name))...)
	}
	// read opens the cluster's connection and reads the Cluster through it.
	var cleanups []func()
	defer func() {
		for _, c := range cleanups {
			c()
		}
	}()
	read := func() (string, *capi.ClusterResult, string, error) {
		kubeconfig, cleanup, err := r.managementKubeconfig(ctx, &data, cp)
		if cleanup != nil {
			cleanups = append(cleanups, cleanup)
		}
		if err != nil {
			return "", nil, "Management cluster connection", err
		}
		result, err := r.manager.GetClusterInfo(
			ctx,
			kubeconfig,
			data.Name.ValueString(),
			data.Namespace.ValueString(),
		)
		return kubeconfig, result, "Reading cluster", err
	}
	kubeconfig, result, failed, err := read()
	if _, hosted := hostedConnection(ctx, &data); hosted && err != nil &&
		!errors.Is(err, capi.ErrClusterNotFound) {
		// The captured root credential no longer gets in (cluster_self_hosted.go):
		// the configured connection is the way back, and a read through it
		// captures the credential again.
		captured := data.ProviderSecrets
		data.ProviderSecrets = types.DynamicNull()
		k, res, _, retryErr := read()
		if retryErr == nil || errors.Is(retryErr, capi.ErrClusterNotFound) {
			tflog.Warn(ctx, "The captured root credential did not reach the cluster; "+
				"read through the configured connection instead",
				map[string]any{"error": err.Error()})
			kubeconfig, result, err = k, res, retryErr
		} else {
			data.ProviderSecrets = captured
		}
	}
	if err != nil && !errors.Is(err, capi.ErrClusterNotFound) {
		keepState(
			unfinishedCreate,
			failed,
			fmt.Sprintf("Cluster %s was not refreshed: %s.", subject, err),
		)
		return
	}

	if errors.Is(err, capi.ErrClusterNotFound) {
		if dcp.MovedTo != nil {
			// An interrupted destroy moved the objects to a bootstrap
			// cluster: the Cluster is gone from here but not deleted, and the
			// next destroy continues there (Delete's resume). Dropping the
			// resource would orphan that cluster and the machines it holds.
			keepState(
				true,
				"Cluster moved by an interrupted destroy",
				fmt.Sprintf(
					"Cluster %s was moved to bootstrap cluster %s on %s by a destroy that did not finish; run terraform destroy again to finish it.",
					subject,
					dcp.MovedTo.Name,
					dcp.MovedTo.Host,
				),
			)
			return
		}
		// The Cluster object is gone from a reachable management cluster:
		// deleted out of band. Drop it from state so the next apply recreates it.
		tflog.Warn(
			ctx,
			"Cluster no longer exists on the management cluster, removing it from state",
			map[string]any{"error": err.Error()},
		)
		resp.State.RemoveResource(ctx)
		return
	}

	self, selfKnown, d := recordManagesItself(ctx, resp.Private, &data, kubeconfig)
	resp.Diagnostics.Append(d...)
	resp.Diagnostics.Append(
		refreshCheckpointKubeconfig(ctx, resp.Private, &data, cp, kubeconfig, selfManaged)...)

	phase := capi.PhaseReady
	if prevStatus != nil && !prevStatus.Phase.IsNull() && prevStatus.Phase.ValueString() != "" {
		phase = capi.Phase(prevStatus.Phase.ValueString())
	}
	resp.Diagnostics.Append(setStatusWithFallback(ctx, &data, result, prevStatus, phase)...)
	if phase == capi.PhaseReady {
		// The inputs the Cluster carries, once it is the truth (cluster_drift.go).
		resp.Diagnostics.Append(refreshIntent(ctx, prior, result.Inputs)...)
	}
	r.refreshRootCredential(ctx, &data, kubeconfig, self, selfKnown)
	resp.Diagnostics.Append(setRef(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if selfManaged && pivotComplete(extractStatus(ctx, &data)) {
		resp.Diagnostics.Append(refreshRefToken(ctx, &data, kubeconfig)...)
	}

	resp.Diagnostics.Append(setV7(ctx, &resp.State, prior, &data)...)
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, namespacedIdentity(data.Namespace, data.Name))...)
}

func (r *clusterResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	stored, d6, d := getV6(ctx, req.State.Get)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	data := *d6
	ctx = engineContext(ctx, "capi_cluster", data.Namespace.ValueString(), data.Name.ValueString())
	// The plan refuses this already; a replacement forced with -replace,
	// or a plan made before the cluster was recorded as managing itself,
	// stops here.
	refusal, d := deletionRefusal(ctx, &data, req.Private, "destroy", nil)
	resp.Diagnostics.Append(d...)
	if refusal != "" {
		resp.Diagnostics.AddError("Cluster is protected", refusal)
		return
	}

	deleteTimeout, timeoutDiags := data.Timeouts.Delete(ctx, defaultClusterDeleteTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()

	cp, d := loadCheckpoint(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	dcp, d := loadDeleteCheckpoint(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}

	mgmt, _ := extractManagement(ctx, &data)
	selfManaged := mgmt != nil && mgmt.SelfManaged.ValueBool()
	status := extractStatus(ctx, &data)
	bootstrapName := bootstrapNameFrom(status, cp)

	deleteSecrets, d := providerSecretsFromDynamic(ctx, data.ProviderSecrets)
	resp.Diagnostics.Append(d...)
	deleteOpts := capi.DeleteClusterOptions{
		Name:            data.Name.ValueString(),
		Namespace:       data.Namespace.ValueString(),
		ProviderSecrets: deleteSecrets,
	}
	// The configuration the cluster was created with: a self-managed cluster
	// is deleted through a fresh bootstrap cluster initialised the same way.
	spec, d := buildCreateOptions(ctx, &data)
	if d.HasError() {
		resp.Diagnostics.Append(d...)
		return
	}
	resp.Diagnostics.Append(applyStackOptions(ctx, spec, stored, nil, nil)...)
	if resp.Diagnostics.HasError() {
		return
	}
	spec.ProviderSecrets = deleteSecrets
	deleteOpts.Spec = *spec
	deleteOpts.Wait = spec.Wait
	if !selfManaged {
		manifests, d := previousManagementManifests(ctx, &data, true)
		resp.Diagnostics.Append(d...)
		deleteOpts.ManagementManifests = manifests
		adopted, d := loadAdoptedProviders(ctx, req.Private)
		resp.Diagnostics.Append(d...)
		set, d := uninstallSet(ctx, &data, adopted)
		resp.Diagnostics.Append(d...)
		deleteOpts.UninstallSet = set
		deleteOpts.ProviderInstaller = providerInstallerKind(ctx, &data)
	}

	// A create that never moved management: whatever exists is on the
	// bootstrap cluster. A kind cluster is reachable and deleted through
	// (from the machine it runs on); a live node (CoreOS, Kairos) is powered
	// off, which takes its objects with it.
	if selfManaged && !onItself(status, cp) {
		if bootstrapName == "" {
			if bootstrapStarted(status, cp) {
				// Something was stood up, and neither status nor the
				// checkpoint says where: forgetting the resource would
				// leave it running.
				resp.Diagnostics.AddError(
					"Bootstrap cluster unknown",
					fmt.Sprintf(
						"The unfinished create of cluster %s (phase %s) left a bootstrap cluster whose name is not recorded; delete it by hand and remove the resource from state, or resume the create with terraform apply first.",
						data.Name.ValueString(),
						status.Phase.ValueString(),
					),
				)
			}
			// Nothing was started: nothing to tear down.
			return
		}
		if err := foreignKind(
			cp.Bootstrap,
			fmt.Sprintf("The unfinished create of cluster %s", data.Name.ValueString()),
		); err != nil {
			resp.Diagnostics.AddError("Bootstrap cluster on another machine", err.Error())
			return
		}
		if typ := bootstrapType(ctx, &data); liveNode(typ) {
			if typed, d := r.managerFor(ctx, &data); !d.HasError() {
				if err := typed.DeleteBootstrapCluster(
					ctx,
					bootstrapName,
					deleteSecrets,
				); err != nil {
					resp.Diagnostics.AddError(
						"Bootstrap Node Error",
						fmt.Sprintf(
							"Could not power off the %s bootstrap node %s: %s",
							typ,
							bootstrapName,
							err,
						),
					)
				}
			} else {
				resp.Diagnostics.Append(d...)
			}
			return
		}
		kubeconfig, err := r.manager.BootstrapKubeconfig(ctx, bootstrapName)
		if err != nil {
			resp.Diagnostics.AddError(
				"Cluster Deletion Error",
				fmt.Sprintf(
					"Cannot reach the bootstrap cluster %s of the unfinished create of %s: %s",
					bootstrapName,
					data.Name.ValueString(),
					err,
				),
			)
			return
		}
		deleteOpts.ManagementKubeconfig = kubeconfig
		deleteOpts.DeleteBootstrap = true
		deleteOpts.BootstrapName = bootstrapName
		if err := r.manager.DeleteCluster(ctx, deleteOpts); err != nil {
			resp.Diagnostics.AddError(
				"Cluster Deletion Error",
				fmt.Sprintf("Failed to delete cluster: %s", err),
			)
		}
		return
	}

	if selfManaged {
		if err := foreignKind(
			dcp.MovedTo,
			fmt.Sprintf("The interrupted deletion of cluster %s", data.Name.ValueString()),
		); err != nil {
			resp.Diagnostics.AddError("Bootstrap cluster on another machine", err.Error())
			return
		}
	}
	kubeconfig, cleanup, err := r.managementKubeconfig(ctx, &data, cp)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		resp.Diagnostics.AddError(
			"Cluster Deletion Error",
			fmt.Sprintf(
				"Cannot reach the management cluster of %s: %s",
				data.Name.ValueString(),
				err,
			),
		)
		return
	}
	deleteOpts.ManagementKubeconfig = kubeconfig
	deleteOpts.SelfManaged = selfManaged
	deleteOpts.Checkpoint = dcp

	// The default manager runs kind bootstrap clusters: it deletes a plain
	// cluster and reverse-pivots a self-managed one.
	mgr := r.manager
	if typ := bootstrapType(ctx, &data); selfManaged && liveNode(typ) && bootstrapName != "" &&
		!cp.Done(capi.StepBootstrapDeleted) {
		// A disposable node is powered off right after the pivot. When that
		// failed, status.bootstrap_cluster is still set: power it off now
		// through its bootstrapper, before the reverse pivot.
		if typed, d := r.managerFor(ctx, &data); !d.HasError() {
			if err := typed.DeleteBootstrapCluster(ctx, bootstrapName, deleteSecrets); err != nil {
				resp.Diagnostics.AddWarning(
					"Bootstrap Node Warning",
					fmt.Sprintf("Could not power off the %s bootstrap node: %s", typ, err),
				)
			}
		} else {
			resp.Diagnostics.Append(d...)
		}
	}
	if err := mgr.DeleteCluster(ctx, deleteOpts); errors.Is(err, capi.ErrBootstrapLeft) {
		// The cluster is gone; only the kind cluster the destroy went
		// through could not be removed. The resource leaves state and the
		// operator removes the kind cluster.
		resp.Diagnostics.AddWarning(
			"Bootstrap cluster left running",
			fmt.Sprintf(
				"Cluster %s is deleted, but the bootstrap cluster the destroy reverse-pivoted through could not be: %s. Delete it by hand (kind delete cluster).",
				data.Name.ValueString(),
				err,
			),
		)
	} else if err != nil {
		// A deletion that did not finish keeps the resource: the user fixes
		// the cause and destroys again. A plain error, not a warning, or
		// Terraform would forget machines that are still provisioned. Where
		// the objects went is recorded so the next destroy finds them (the
		// reverse pivot always runs a kind bootstrap on this machine).
		if dcp.MovedTo != nil && dcp.MovedTo.Type == "" {
			dcp.MovedTo.Type, dcp.MovedTo.Host = "kind", runnerHost()
		}
		resp.Diagnostics.Append(saveDeleteCheckpoint(ctx, resp.Private, dcp)...)
		resp.Diagnostics.AddError(
			"Cluster Deletion Error",
			fmt.Sprintf("Failed to delete cluster: %s", err),
		)
		return
	}
	if !selfManaged {
		// The generated ClusterClass and templates belong to the cluster
		// alone; on a management cluster that stays they go with it.
		r.deleteGeneratedClass(ctx, &data, req.Private, &resp.Diagnostics)
	}
}

// generatedClassName is the ClusterClass the cluster's objects were rendered
// with: the class block's name, else the cluster's (a v7 stack has no class
// block and names its class after the cluster).
func generatedClassName(ctx context.Context, data *clusterV6Model) string {
	if !data.Class.IsNull() {
		return className(ctx, data)
	}
	return data.Name.ValueString()
}

// deleteGeneratedClass deletes, from an existing management cluster, the
// ClusterClass the cluster generated (class mode) and every template it
// recorded. A failure is a warning: the cluster itself is gone.
func (r *clusterResource) deleteGeneratedClass(
	ctx context.Context,
	data *clusterV6Model,
	private privateReader,
	diags *diag.Diagnostics,
) {
	rec, d := loadTemplateRecord(ctx, private)
	diags.Append(d...)
	name := generatedClassName(ctx, data)
	templates := append(recordedTemplates(rec.Current), rec.Retired...)
	if name == "" && len(templates) == 0 {
		return
	}
	conn, cleanup, err := r.externalConnection(ctx, data)
	defer cleanup()
	var client *capi.ObjectClient
	var catalog *capi.KindCatalog
	if err == nil {
		client, err = capi.NewObjectClient(conn.Cluster, capi.DefaultFieldManager)
	}
	if err == nil {
		catalog, err = client.Catalog(ctx)
	}
	if err == nil {
		err = capi.DeleteGeneratedClass(
			ctx,
			client,
			catalog,
			data.Namespace.ValueString(),
			name,
			templates,
		)
	}
	if err != nil {
		diags.AddWarning("Generated class left in place", fmt.Sprintf(
			"Deleting ClusterClass %q and the cluster's templates: %s.", name, err))
	}
}

// bootstrapOnFailure is management.bootstrap.on_failure, resume by default.
func bootstrapOnFailure(ctx context.Context, data *clusterV6Model) string {
	mgmt, _ := extractManagement(ctx, data)
	bs, _ := extractManagementBootstrap(ctx, mgmt)
	if bs == nil || bs.OnFailure.IsNull() || bs.OnFailure.IsUnknown() ||
		bs.OnFailure.ValueString() == "" {
		return onFailureResume
	}
	return bs.OnFailure.ValueString()
}

// --- Computed Field Helpers ---

func (r *clusterResource) ensureManagementComputed(
	ctx context.Context,
	data *clusterV6Model,
) {
	mgmt, _ := extractManagement(ctx, data)
	if mgmt == nil {
		m := nullManagement()
		mgmt = &m
	}
	if mgmt.Uninstall.IsUnknown() || mgmt.Uninstall.IsNull() {
		mgmt.Uninstall = types.BoolValue(false)
	}
	if mgmt.Bootstrap.IsUnknown() {
		mgmt.Bootstrap = types.ObjectNull(managementBootstrapAttrTypes())
	}
	if mgmt.Providers.IsUnknown() {
		mgmt.Providers = types.ObjectNull(providersAttrTypes())
	}
	val, _ := types.ObjectValueFrom(ctx, managementAttrTypes(), mgmt)
	data.Management = val
}

// defaultWaitValue is `wait` when unset: the default conditions.
func defaultWaitValue() types.Object {
	return types.ObjectValueMust(waitAttrTypes(), map[string]attr.Value{
		"conditions": types.ListValueMust(
			types.StringType,
			[]attr.Value{types.StringValue(defaultWaitCondition)},
		),
	})
}

// ensureWaitComputed fills `wait` on a model the schema default did not
// reach (one built by hand, or planned unknown by an older provider).
func (r *clusterResource) ensureWaitComputed(ctx context.Context, data *clusterV6Model) {
	wait, _ := extractWait(ctx, data)
	if wait == nil {
		wait = &waitModel{
			Conditions: types.ListValueMust(
				types.StringType,
				[]attr.Value{types.StringValue(defaultWaitCondition)},
			),
		}
	}
	if wait.Conditions.IsUnknown() {
		wait.Conditions = types.ListValueMust(
			types.StringType,
			[]attr.Value{types.StringValue(defaultWaitCondition)},
		)
	}
	val, _ := types.ObjectValueFrom(ctx, waitAttrTypes(), wait)
	data.Wait = val
}

// --- state upgrades ---

// UpgradeState refuses every earlier schema: schema 7 renders a typed stack
// that no earlier state records, so a cluster is removed from state and
// imported (design §5.4).
func (r *clusterResource) UpgradeState(context.Context) map[int64]resource.StateUpgrader {
	out := map[int64]resource.StateUpgrader{}
	for v := int64(0); v < clusterSchemaVersion; v++ {
		out[v] = resource.StateUpgrader{
			StateUpgrader: func(
				_ context.Context,
				req resource.UpgradeStateRequest,
				resp *resource.UpgradeStateResponse,
			) {
				resp.Diagnostics.AddError(
					"capi_cluster state cannot be upgraded",
					olderStateRefusal(v, req.RawState),
				)
			},
		}
	}
	return out
}

// olderStateRefusal names the cluster an older state records and the way
// from it to schema 7.
func olderStateRefusal(version int64, raw *tfprotov6.RawState) string {
	var prior struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	}
	if raw != nil {
		_ = json.Unmarshal(raw.JSON, &prior)
	}
	if prior.Namespace == "" {
		prior.Namespace = "default"
	}
	return fmt.Sprintf(
		"capi_cluster %[2]s/%[3]s has schema-%[1]d state; schema %[4]d renders a typed stack and cannot convert it. "+
			"Remove it from state and import it: terraform state rm <address> && terraform import <address> %[2]s/%[3]s@<context>",
		version,
		prior.Namespace,
		prior.Name,
		clusterSchemaVersion,
	)
}

// nullJSON is a JSON null for the raw-state rewrites.
var nullJSON = json.RawMessage("null")

func rawJSONUpgrader(from int, upgrade func([]byte) ([]byte, error)) resource.StateUpgrader {
	return resource.StateUpgrader{
		StateUpgrader: func(_ context.Context, req resource.UpgradeStateRequest, resp *resource.UpgradeStateResponse) {
			if req.RawState == nil || len(req.RawState.JSON) == 0 {
				resp.Diagnostics.AddError(
					"Unable to upgrade state",
					fmt.Sprintf("Missing raw state for schema version %d.", from),
				)
				return
			}
			out, err := upgrade(req.RawState.JSON)
			if err != nil {
				resp.Diagnostics.AddError(
					"Unable to upgrade state",
					fmt.Sprintf(
						"Upgrading capi_cluster state from schema version %d: %s",
						from,
						err,
					),
				)
				return
			}
			resp.DynamicValue = &tfprotov6.DynamicValue{JSON: out}
		},
	}
}
