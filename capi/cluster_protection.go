// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// Deletion protection.
//
// A cluster whose management connection reaches the cluster itself (a
// self-hosting cluster imported with `management` naming its own
// kubeconfig) is managed as an external one, so destroying it deletes its
// Cluster object on the cluster itself: Cluster API then deletes every
// Machine, the nodes running its own controllers among them, and whatever
// their disks hold. deletion_protection refuses that, at plan time
// (ModifyPlan) and again in Delete, for a destroy and for a replacement
// alike:
//
//   - true refuses every destroy and replacement;
//   - false refuses none;
//   - unset refuses them for a cluster recorded as managing itself, which
//     the import and every Read that can tell write to private state
//     (privateKeyManagesItself). A self-managed cluster is not covered: its
//     destroy is the designed reverse pivot.
//
// Only the value in state counts, as Delete sees nothing else: a protected
// cluster takes an apply of `false` before the destroy.

// privateKeyManagesItself is present while the cluster is recorded as
// managing itself.
const privateKeyManagesItself = "manages_itself"

// managesItselfVersion is the version of managesItselfRecord.
const managesItselfVersion = 1

// managesItselfRecord is the value of privateKeyManagesItself.
type managesItselfRecord struct {
	Version int `json:"v"`
}

// managesItselfTimeout bounds the check a Read makes, so a workload API
// that does not answer cannot stall a refresh.
const managesItselfTimeout = 15 * time.Second

// managesItselfAt reports whether the management cluster the kubeconfig
// reaches is the cluster its Cluster namespace/name describes. A variable so
// tests run without a cluster.
var managesItselfAt = func(
	ctx context.Context,
	kubeconfig, namespace, name string,
) (bool, error) {
	client, err := capi.NewObjectClient(
		&capi.Cluster{Name: "management", KubeconfigPath: kubeconfig},
		capi.DefaultFieldManager,
	)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, managesItselfTimeout)
	defer cancel()
	return capi.ManagesItself(ctx, client, namespace, name)
}

// saveManagesItself records whether the cluster manages itself.
func saveManagesItself(ctx context.Context, w privateWriter, self bool) diag.Diagnostics {
	if !self {
		return w.SetKey(ctx, privateKeyManagesItself, nil)
	}
	return savePrivateJSON(
		ctx,
		w,
		privateKeyManagesItself,
		managesItselfRecord{Version: managesItselfVersion},
	)
}

// recordManagesItself records, on a Read through the management kubeconfig,
// whether a cluster that is not self-managed manages itself, and returns
// what it found. A check that cannot tell keeps what was recorded (known is
// false then, and for a self-managed cluster, which is never checked).
func recordManagesItself(
	ctx context.Context,
	w privateWriter,
	data *clusterV6Model,
	kubeconfig string,
) (self, known bool, diags diag.Diagnostics) {
	if mgmt, _ := extractManagement(ctx, data); mgmt != nil && mgmt.SelfManaged.ValueBool() {
		return false, false, nil
	}
	start := time.Now()
	self, err := managesItselfAt(
		ctx,
		kubeconfig,
		data.Namespace.ValueString(),
		data.Name.ValueString(),
	)
	if err != nil {
		tflog.Warn(ctx, "Could not tell whether the cluster manages itself", map[string]any{
			"error":   err.Error(),
			"elapsed": time.Since(start).Round(time.Millisecond).String(),
		})
		return false, false, nil
	}
	return self, true, saveManagesItself(ctx, w, self)
}

// recordedManagesItself reports whether the cluster is recorded as managing
// itself.
func recordedManagesItself(ctx context.Context, r privateReader) (bool, diag.Diagnostics) {
	if r == nil {
		return false, nil
	}
	raw, diags := r.GetKey(ctx, privateKeyManagesItself)
	if diags.HasError() || len(raw) == 0 {
		return false, diags
	}
	var rec managesItselfRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		// Anything recorded says the cluster manages itself.
		return true, diags
	}
	diags.Append(
		checkPrivateVersion("self-management record", rec.Version, managesItselfVersion)...)
	return true, diags
}

// deletionRefusal explains why the cluster in state may not be destroyed
// (verb "destroy") or replaced (verb "replace", because the attributes in
// because change), or returns "" when it may.
func deletionRefusal(
	ctx context.Context,
	state *clusterV6Model,
	r privateReader,
	verb string,
	because path.Paths,
) (string, diag.Diagnostics) {
	subject := capi.ObjectKey(state.Namespace.ValueString(), state.Name.ValueString())
	reason := ""
	if len(because) > 0 {
		names := make([]string, 0, len(because))
		for _, p := range because {
			names = append(names, p.String())
		}
		reason = fmt.Sprintf(" (%s changes)", strings.Join(names, ", "))
	}
	switch {
	case state.DeletionProtection.ValueBool():
		return fmt.Sprintf(
			"Cluster %s has deletion_protection = true, so this plan cannot %s it%s. "+
				"Apply deletion_protection = false first if that is what you want.",
			subject, verb, reason,
		), nil
	case !state.DeletionProtection.IsNull():
		return "", nil
	}
	if mgmt, _ := extractManagement(ctx, state); mgmt != nil && mgmt.SelfManaged.ValueBool() {
		// A cluster that hosts itself: its destroy is the reverse pivot.
		// An unfinished create may go (it cleans its bootstrap up); a
		// finished one holds its own nodes, as one that manages itself.
		if !pivotComplete(extractStatus(ctx, state)) {
			return "", nil
		}
		return fmt.Sprintf(
			"Cluster %s hosts itself: its Cluster API objects live on the cluster they describe. "+
				"This plan would %s it%s, which deletes every Machine, the nodes running its controllers among them, "+
				"with whatever their disks hold. "+
				"To stop managing it without deleting anything, use a removed block with destroy = false "+
				"(or terraform state rm). To %s it anyway, apply deletion_protection = false first.",
			subject, verb, reason, verb,
		), nil
	}
	self, diags := recordedManagesItself(ctx, r)
	if !self || diags.HasError() {
		return "", diags
	}
	return fmt.Sprintf(
		"Cluster %s manages itself: its management connection reaches the cluster it describes. "+
			"This plan would %s it%s, which deletes its Cluster object on the cluster itself, "+
			"and Cluster API would then delete every Machine, the nodes running its controllers among them, "+
			"with whatever their disks hold. "+
			"To stop managing it without deleting anything, use a removed block with destroy = false "+
			"(or terraform state rm). To %s it anyway, apply deletion_protection = false first.",
		subject, verb, reason, verb,
	), diags
}

// plannedReplacements returns the attributes whose planned change replaces
// the cluster. The framework runs the attribute plan modifiers before
// ModifyPlan but does not tell it what they decided, so this runs them again
// on the same request, every attribute outside a collection (the schema
// test checks that none inside one can replace the cluster). Nested
// attributes are visited only below a known, non-null planned object, as
// the framework visits them.
func plannedReplacements(
	ctx context.Context,
	req resource.ModifyPlanRequest,
) (path.Paths, diag.Diagnostics) {
	var (
		out   path.Paths
		diags diag.Diagnostics
	)
	s, ok := req.Plan.Schema.(schema.Schema)
	if !ok {
		return nil, nil
	}
	var walk func(attrs map[string]schema.Attribute, parent path.Path)
	walk = func(attrs map[string]schema.Attribute, parent path.Path) {
		for _, name := range slices.Sorted(maps.Keys(attrs)) {
			a, p := attrs[name], parent.AtName(name)
			replace, d := requiresReplaceAt(ctx, req, p, a)
			diags.Append(d...)
			if replace {
				out = append(out, p)
			}
			nested, ok := a.(schema.SingleNestedAttribute)
			if !ok {
				continue
			}
			var planned types.Object
			if d := req.Plan.GetAttribute(ctx, p, &planned); d.HasError() ||
				planned.IsNull() || planned.IsUnknown() {
				continue
			}
			walk(nested.Attributes, p)
		}
	}
	walk(s.Attributes, path.Empty())
	return out, diags
}

// valuesAt reads p from the configuration, the plan and the state.
func valuesAt[T attr.Value](
	ctx context.Context,
	req resource.ModifyPlanRequest,
	p path.Path,
) (config, plan, state T, diags diag.Diagnostics) {
	diags.Append(req.Config.GetAttribute(ctx, p, &config)...)
	diags.Append(req.Plan.GetAttribute(ctx, p, &plan)...)
	diags.Append(req.State.GetAttribute(ctx, p, &state)...)
	return config, plan, state, diags
}

// requiresReplaceAt runs the attribute's plan modifiers, chained as the
// framework chains them, and reports whether one requires replacement.
func requiresReplaceAt(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	p path.Path,
	a schema.Attribute,
) (bool, diag.Diagnostics) {
	switch a := a.(type) {
	case schema.StringAttribute:
		return runReplace(
			ctx,
			req,
			p,
			a.PlanModifiers,
			func(m planmodifier.String, c, pl, st types.String) (bool, types.String, diag.Diagnostics) {
				resp := &planmodifier.StringResponse{PlanValue: pl}
				m.PlanModifyString(ctx, planmodifier.StringRequest{
					Path: p, PathExpression: p.Expression(),
					Config: req.Config, ConfigValue: c,
					Plan: req.Plan, PlanValue: pl,
					State: req.State, StateValue: st,
					Private: req.Private,
				}, resp)
				return resp.RequiresReplace, resp.PlanValue, resp.Diagnostics
			},
		)
	case schema.BoolAttribute:
		return runReplace(ctx, req, p, a.PlanModifiers,
			func(m planmodifier.Bool, c, pl, st types.Bool) (bool, types.Bool, diag.Diagnostics) {
				resp := &planmodifier.BoolResponse{PlanValue: pl}
				m.PlanModifyBool(ctx, planmodifier.BoolRequest{
					Path: p, PathExpression: p.Expression(),
					Config: req.Config, ConfigValue: c,
					Plan: req.Plan, PlanValue: pl,
					State: req.State, StateValue: st,
					Private: req.Private,
				}, resp)
				return resp.RequiresReplace, resp.PlanValue, resp.Diagnostics
			})
	case schema.Int64Attribute:
		return runReplace(
			ctx,
			req,
			p,
			a.PlanModifiers,
			func(m planmodifier.Int64, c, pl, st types.Int64) (bool, types.Int64, diag.Diagnostics) {
				resp := &planmodifier.Int64Response{PlanValue: pl}
				m.PlanModifyInt64(ctx, planmodifier.Int64Request{
					Path: p, PathExpression: p.Expression(),
					Config: req.Config, ConfigValue: c,
					Plan: req.Plan, PlanValue: pl,
					State: req.State, StateValue: st,
					Private: req.Private,
				}, resp)
				return resp.RequiresReplace, resp.PlanValue, resp.Diagnostics
			},
		)
	case schema.SingleNestedAttribute:
		return runReplace(ctx, req, p, a.PlanModifiers, objectReplace(ctx, req, p))
	case schema.ObjectAttribute:
		return runReplace(ctx, req, p, a.PlanModifiers, objectReplace(ctx, req, p))
	case schema.MapNestedAttribute:
		return runReplace(ctx, req, p, a.PlanModifiers, mapReplace(ctx, req, p))
	case schema.MapAttribute:
		return runReplace(ctx, req, p, a.PlanModifiers, mapReplace(ctx, req, p))
	case schema.ListNestedAttribute:
		return runReplace(ctx, req, p, a.PlanModifiers, listReplace(ctx, req, p))
	case schema.ListAttribute:
		return runReplace(ctx, req, p, a.PlanModifiers, listReplace(ctx, req, p))
	case schema.DynamicAttribute:
		return runReplace(
			ctx,
			req,
			p,
			a.PlanModifiers,
			func(m planmodifier.Dynamic, c, pl, st types.Dynamic) (bool, types.Dynamic, diag.Diagnostics) {
				resp := &planmodifier.DynamicResponse{PlanValue: pl}
				m.PlanModifyDynamic(ctx, planmodifier.DynamicRequest{
					Path: p, PathExpression: p.Expression(),
					Config: req.Config, ConfigValue: c,
					Plan: req.Plan, PlanValue: pl,
					State: req.State, StateValue: st,
					Private: req.Private,
				}, resp)
				return resp.RequiresReplace, resp.PlanValue, resp.Diagnostics
			},
		)
	}
	return false, nil
}

// runReplace reads the attribute's values and runs its modifiers in order,
// each on the plan value the one before returned.
func runReplace[M any, T attr.Value](
	ctx context.Context,
	req resource.ModifyPlanRequest,
	p path.Path,
	modifiers []M,
	run func(m M, config, plan, state T) (bool, T, diag.Diagnostics),
) (bool, diag.Diagnostics) {
	if len(modifiers) == 0 {
		return false, nil
	}
	config, plan, state, diags := valuesAt[T](ctx, req, p)
	if diags.HasError() {
		return false, diags
	}
	for _, m := range modifiers {
		replace, next, d := run(m, config, plan, state)
		diags.Append(d...)
		if replace {
			return true, diags
		}
		plan = next
	}
	return false, diags
}

func objectReplace(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	p path.Path,
) func(planmodifier.Object, types.Object, types.Object, types.Object) (bool, types.Object, diag.Diagnostics) {
	return func(m planmodifier.Object, c, pl, st types.Object) (bool, types.Object, diag.Diagnostics) {
		resp := &planmodifier.ObjectResponse{PlanValue: pl}
		m.PlanModifyObject(ctx, planmodifier.ObjectRequest{
			Path: p, PathExpression: p.Expression(),
			Config: req.Config, ConfigValue: c,
			Plan: req.Plan, PlanValue: pl,
			State: req.State, StateValue: st,
			Private: req.Private,
		}, resp)
		return resp.RequiresReplace, resp.PlanValue, resp.Diagnostics
	}
}

func mapReplace(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	p path.Path,
) func(planmodifier.Map, types.Map, types.Map, types.Map) (bool, types.Map, diag.Diagnostics) {
	return func(m planmodifier.Map, c, pl, st types.Map) (bool, types.Map, diag.Diagnostics) {
		resp := &planmodifier.MapResponse{PlanValue: pl}
		m.PlanModifyMap(ctx, planmodifier.MapRequest{
			Path: p, PathExpression: p.Expression(),
			Config: req.Config, ConfigValue: c,
			Plan: req.Plan, PlanValue: pl,
			State: req.State, StateValue: st,
			Private: req.Private,
		}, resp)
		return resp.RequiresReplace, resp.PlanValue, resp.Diagnostics
	}
}

func listReplace(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	p path.Path,
) func(planmodifier.List, types.List, types.List, types.List) (bool, types.List, diag.Diagnostics) {
	return func(m planmodifier.List, c, pl, st types.List) (bool, types.List, diag.Diagnostics) {
		resp := &planmodifier.ListResponse{PlanValue: pl}
		m.PlanModifyList(ctx, planmodifier.ListRequest{
			Path: p, PathExpression: p.Expression(),
			Config: req.Config, ConfigValue: c,
			Plan: req.Plan, PlanValue: pl,
			State: req.State, StateValue: st,
			Private: req.Private,
		}, resp)
		return resp.RequiresReplace, resp.PlanValue, resp.Diagnostics
	}
}

// controlPlaneInputs are the attributes the control plane's machines are
// built from: the version, the stack's Talos, the rollout, the overrides
// that merge into the templates, and the control-plane provider entry.
var controlPlaneInputs = []path.Path{
	path.Root("kubernetes_version"),
	path.Root("stack").AtName("tinkerbell_talos").AtName("talos"),
	path.Root("control_plane").AtName("rollout"),
	path.Root("overrides"),
	path.Root("providers").AtName("control_plane"),
}

// changedControlPlaneInputs names the control-plane inputs an update
// changes. A dynamic value compares by content, so a value whose type alone
// differs (a tuple read back where the configuration has a list) is not a
// change; an unknown planned value may be one, so it counts.
func changedControlPlaneInputs(ctx context.Context, req resource.ModifyPlanRequest) []string {
	var changed []string
	for _, p := range controlPlaneInputs {
		var planned, prior attr.Value
		if d := req.Plan.GetAttribute(ctx, p, &planned); d.HasError() {
			continue
		}
		if d := req.State.GetAttribute(ctx, p, &prior); d.HasError() {
			continue
		}
		if !sameInput(planned, prior) {
			changed = append(changed, p.String())
		}
	}
	return changed
}

// sameInput compares two values by content.
func sameInput(a, b attr.Value) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.Equal(b) {
		return true
	}
	if a.IsUnknown() || b.IsUnknown() {
		return false
	}
	ga, err := goFromAttr(a)
	if err != nil {
		return false
	}
	gb, err := goFromAttr(b)
	if err != nil {
		return false
	}
	ma, aMap := ga.(map[string]any)
	mb, bMap := gb.(map[string]any)
	if aMap && bMap {
		return subsetEqual(ma, mb) && subsetEqual(mb, ma)
	}
	return valuesEqual(ga, gb)
}

// controlPlaneRolloutWarning is the plan-time warning for an update that
// changes what the control plane is built from.
func controlPlaneRolloutWarning(subject string, changed []string) string {
	return fmt.Sprintf(
		"This update changes what the control plane of cluster %s is built from (%s). "+
			"Cluster API brings each control-plane machine up to date in place when an in-place update extension accepts the change, "+
			"and otherwise replaces the machine, one at a time. "+
			"Under a rollout strategy with maxSurge 0 the old machine is deleted before its replacement exists, "+
			"and whatever its disk holds, local-path volumes included, is lost with it.",
		subject,
		strings.Join(changed, ", "),
	)
}
