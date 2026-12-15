// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// clusterPlanWarnings is one warning listing what applying rendered changes
// on the management cluster that the plan cannot show (capi.ObjectChanges):
// objects created, ClusterClass fields changed, fields taken from other
// managers, BMC passwords sent again, install Task fields written with
// force. Nothing to list, no warning.
func clusterPlanWarnings(
	ctx context.Context,
	client *capi.ObjectClient,
	rendered []unstructured.Unstructured,
	takeOver bool,
) diag.Diagnostics {
	var diags diag.Diagnostics
	changes := capi.ObjectChanges(ctx, client, rendered, takeOver)
	if len(changes) == 0 {
		return diags
	}
	diags.AddWarning(
		"Object changes the plan does not show",
		"Applying this plan also changes objects on the management cluster:\n- "+
			strings.Join(changes, "\n- "),
	)
	return diags
}

// planWarningsTimeout bounds what a plan spends reading the cluster for
// clusterPlanWarnings.
const planWarningsTimeout = 30 * time.Second

// renderedInputs are the attributes the objects an apply writes render
// from: while any is unknown the plan cannot render them.
var renderedInputs = []string{
	"kubernetes_version", "network", "stack", "control_plane", "addresses", "cni",
}

// planObjectChanges renders the objects an apply of opts writes on the
// management cluster opts names (on the manager a configured capi_cluster
// runs on), and opens a client on it: the seam a plan reaches the cluster
// through.
var planObjectChanges = func(
	ctx context.Context,
	opts capi.CreateClusterOptions,
) (*capi.ObjectClient, []unstructured.Unstructured, error) {
	client, err := capi.NewObjectClient(
		&capi.Cluster{Name: "management", KubeconfigPath: opts.ManagementKubeconfig},
		capi.DefaultFieldManager,
	)
	if err != nil {
		return nil, nil, err
	}
	rendered, err := newClusterManager().RenderObjects(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	return client, rendered, nil
}

// planWarnings is clusterPlanWarnings for the update plan planned of a
// ready cluster (state, cp): nothing while the inputs are unknown, when only
// bootstrap or timeouts change (nothing is applied), or when the cluster
// cannot be reached or rendered, which the apply reports.
func (r *clusterResource) planWarnings(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	planned tfsdk.Plan,
	state *clusterV6Model,
	cp *capi.Checkpoint,
) diag.Diagnostics {
	for _, name := range renderedInputs {
		v, _, err := tftypes.WalkAttributePath(
			planned.Raw, tftypes.NewAttributePath().WithAttributeName(name))
		if tv, ok := v.(tftypes.Value); err != nil || !ok || !tv.IsFullyKnown() {
			return nil
		}
	}
	if only, d := tuningOnly(planned, req.State); d.HasError() || only {
		return nil
	}
	skip := func(why string, err error) diag.Diagnostics {
		tflog.Debug(ctx, "plan warnings skipped: "+why, map[string]any{"error": err})
		return nil
	}
	plan, _, d := getV6(ctx, planned.Get)
	if d.HasError() {
		return skip("reading the plan", diagsError("plan warnings", d))
	}
	prior, _, d := getV6(ctx, req.State.Get)
	if d.HasError() {
		return skip("reading the state", diagsError("plan warnings", d))
	}
	machines, d := controlPlaneMachinesMap(ctx, prior)
	passwords, d2 := configPasswords(ctx, req.Config, &machines)
	d.Append(d2...)
	if d.HasError() {
		return skip("reading the BMC passwords", diagsError("plan warnings", d))
	}
	opts, d := buildCreateOptionsV7(ctx, plan, prior, passwords)
	if d.HasError() {
		return skip("rendering the options", diagsError("plan warnings", d))
	}
	rec, d := loadTemplateRecord(ctx, req.Private)
	if d.HasError() {
		return skip("reading the template record", diagsError("plan warnings", d))
	}
	opts.Recorded, opts.RecordedKinds = rec.Current, rec.Kinds
	kubeconfig, cleanup, err := r.managementKubeconfig(ctx, state, cp)
	if err != nil {
		return skip("reaching the cluster", err)
	}
	if cleanup != nil {
		defer cleanup()
	}
	opts.ManagementKubeconfig = kubeconfig
	ctx, cancel := context.WithTimeout(ctx, planWarningsTimeout)
	defer cancel()
	client, rendered, err := planObjectChanges(ctx, *opts)
	if err != nil {
		return skip("rendering the objects", err)
	}
	// The scoped token an apply of a cluster that manages itself creates
	// after its run (ensureToken): listed while it does not exist yet.
	if a := objectAttrs(plan.Management); (a == nil || a["cluster"].IsNull()) &&
		opts.Stack != nil && opts.Stack.Stack != nil {
		rendered = append(rendered,
			capi.TokenObjects(plan.Namespace.ValueString(), plan.Name.ValueString(), nil)...)
	}
	// The Cluster API Operator objects an operator-mode apply writes for the
	// providers it adds or changes (an import's first apply: all of them).
	if _, plan6, d := getV6(ctx, planned.Get); !d.HasError() {
		rendered = append(rendered, operatorPlanObjects(ctx, state, plan6)...)
	}
	takeOver, _ := importPending(ctx, req.Private)
	return clusterPlanWarnings(ctx, client, rendered, takeOver)
}
