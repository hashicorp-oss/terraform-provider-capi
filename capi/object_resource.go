// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	_ resource.Resource                   = &objectResource{}
	_ resource.ResourceWithIdentity       = &objectResource{}
	_ resource.ResourceWithUpgradeState   = &objectResource{}
	_ resource.ResourceWithConfigure      = &objectResource{}
	_ resource.ResourceWithImportState    = &objectResource{}
	_ resource.ResourceWithModifyPlan     = &objectResource{}
	_ resource.ResourceWithValidateConfig = &objectResource{}
)

// objectSeedFieldManagerSuffix names the field manager `seed` is applied
// under: this provider's manager with the suffix, so takeover never strips
// it (capi.ownManager).
const objectSeedFieldManagerSuffix = "/seed"

// NewObjectResource returns the capi_object resource.
func NewObjectResource() resource.Resource {
	return &objectResource{}
}

// objectResource is one custom resource of an installed provider on the
// management cluster, server-side applied: the generic form of the typed
// object resources, for the kinds they do not cover (an IPAM pool, a
// MachineHealthCheck of an unusual shape).
type objectResource struct {
	pd *providerData
}

// objectResourceModel is the capi_object model.
type objectResourceModel struct {
	ID             types.String   `tfsdk:"id"`
	Cluster        types.Object   `tfsdk:"cluster"` // clusterRefModel
	APIVersion     types.String   `tfsdk:"api_version"`
	Kind           types.String   `tfsdk:"kind"`
	ProviderType   types.String   `tfsdk:"provider_type"`
	ProviderName   types.String   `tfsdk:"provider_name"`
	Name           types.String   `tfsdk:"name"`
	Namespace      types.String   `tfsdk:"namespace"`
	Labels         types.Map      `tfsdk:"labels"`
	Annotations    types.Map      `tfsdk:"annotations"`
	Spec           types.Dynamic  `tfsdk:"spec"`
	Seed           types.Object   `tfsdk:"seed"` // objectSeedModel
	ForceConflicts types.Bool     `tfsdk:"force_conflicts"`
	Wait           types.Object   `tfsdk:"wait"`
	Manifest       types.String   `tfsdk:"manifest"`
	UID            types.String   `tfsdk:"uid"`
	Status         types.Dynamic  `tfsdk:"status"`
	LastOperation  types.Object   `tfsdk:"last_operation"` // lastOperationModel
	Timeouts       timeouts.Value `tfsdk:"timeouts"`
}

// objectObservations are the capi_object attributes an update returns as
// planned (observations.go).
var objectObservations = []string{"manifest", "status"}

// objectLifecycle names the resource's parts for the shared Create/Update/Delete
// sequence (lifecycle.go).
var objectLifecycle = lifecycle[objectResourceModel]{
	subject: func(_ context.Context, m *objectResourceModel) string { return objectSubject(m) },
	identity: func(_ context.Context, m *objectResourceModel) any {
		return objectIdentity(m.Kind, m.Namespace, m.Name)
	},
	observations:  objectObservations,
	timeouts:      func(m *objectResourceModel) timeouts.Value { return m.Timeouts },
	lastOperation: func(m *objectResourceModel) *types.Object { return &m.LastOperation },
}

// objectManifestInputs are the attributes the object renders from: a plan
// that changes none of them carries `manifest` and `status` over.
var objectManifestInputs = []path.Path{
	path.Root("api_version"),
	path.Root("kind"),
	path.Root("name"),
	path.Root("namespace"),
	path.Root("labels"),
	path.Root("annotations"),
	path.Root("spec"),
}

// objectSeedModel is capi_object's `seed`.
type objectSeedModel struct {
	Spec types.Dynamic `tfsdk:"spec"`
}

func objectSeedAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"spec": types.DynamicType}
}

func (r *objectResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_object"
}

// IdentitySchema implements [resource.ResourceWithIdentity].
func (r *objectResource) IdentitySchema(
	_ context.Context,
	_ resource.IdentitySchemaRequest,
	resp *resource.IdentitySchemaResponse,
) {
	resp.IdentitySchema = objectIdentitySchema()
}

func (r *objectResource) Schema(
	ctx context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	cluster := clusterRefInputAttribute("")
	cluster.MarkdownDescription = "The cluster whose management cluster holds the object: only its `connection` is used." +
		clusterRefUsage + " No change to it replaces the object, and when nothing else changes the update only records it, another `name` or `namespace` included: nothing is contacted, applied or waited for, and the computed attributes stay as they are. A connection not known until apply (its cluster is being created) applies the object to it."
	// Only the connection matters: another cluster name on the same
	// management cluster is not a different object.
	cluster.PlanModifiers = nil
	resp.Schema = schema.Schema{
		Version:             1,
		MarkdownDescription: "One object of an installed provider on the management cluster, server-side applied under this provider's field manager: the generic form of the typed object resources, for kinds they do not cover. `api_version` and `kind` name the object (take them from `data.capi_provider_components`); or give `kind` with `provider_type` and `provider_name` and the version is resolved from the installed CRDs at apply. Read compares every field `spec` sets, and every label and annotation the configuration names, against the live object; fields, labels and annotations a controller adds never show as drift. Import with `kind:namespace/name[@<context>]` (a kind outside the installed providers, such as Tinkerbell's Hardware, as `Hardware.tinkerbell.org`): the import records the `spec` fields, labels and annotations a configuration states, so the first plan after it compares the configuration with the object and ignores everything else on it. For an object this provider applied before, that is what its field manager owns (the object's `managedFields`): what a controller or the `seed` wrote is never recorded, and the configuration that applied the object plans no change. An object this provider never applied records its whole live `spec`, labels and annotations, what controllers wrote included (a Tinkerbell Hardware's `instance.userdata` holds credentials): its first plan is an update in any case, the one that takes the configured fields over, it shows what the configuration leaves out as removed and lists it in a warning, and the apply leaves that on the object and tracks only the configured fields from then on. `terraform plan -generate-config-out` writes out what was recorded.",
		Attributes: map[string]schema.Attribute{
			"cluster": cluster,
			"id": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"api_version": schema.StringAttribute{
				MarkdownDescription: "`group/version`. Resolved from the management cluster's CRDs when unset and `provider_type`/`provider_name` are given.",
				Optional:            true,
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"kind": schema.StringAttribute{
				MarkdownDescription: "Kind.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"provider_type": schema.StringAttribute{
				MarkdownDescription: "With `provider_name`, the provider whose CRDs serve `kind`: `core`, `infrastructure`, `bootstrap`, `control_plane`, `ipam` or `addon`. Only needed when `api_version` is unset.",
				Optional:            true,
			},
			"provider_name": schema.StringAttribute{
				MarkdownDescription: "Provider name as clusterctl knows it.",
				Optional:            true,
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Object name.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"namespace": schema.StringAttribute{
				MarkdownDescription: "Namespace. Default `default`; ignored for cluster-scoped kinds.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("default"),
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"labels": metadataMapAttribute(
				"Labels. Read compares the keys the configuration names against the live object. An import records the labels this provider applied, or every live one on an object it never applied.",
			),
			"annotations": metadataMapAttribute(
				"Annotations. Read compares the keys the configuration names against the live object. An import records the annotations this provider applied, or every live one (except kubectl's `last-applied-configuration`) on an object it never applied.",
			),
			"spec": schema.DynamicAttribute{
				MarkdownDescription: "The object's `spec`, as an object with the CRD's camelCase keys. A `null` member is left out. A field the object carries and `spec` does not set is never compared or planned.",
				Optional:            true,
			},
			"seed": schema.SingleNestedAttribute{
				MarkdownDescription: "Fields applied once, when the object is created, under their own field manager (`" + capi.DefaultFieldManager + objectSeedFieldManagerSuffix + "`, without forcing), and never compared, re-applied or removed afterwards: for fields a controller takes over after create, such as a Tinkerbell Hardware's `networkInterfaces`. Write-only (Terraform 1.11 or later): read from the configuration at create and never stored, so it is in no plan or state, changing it later plans nothing, and an imported object, which never receives it, plans no update for it. A field cannot be set in both `spec` and `seed.spec`.",
				Optional:            true,
				WriteOnly:           true,
				Attributes: map[string]schema.Attribute{
					"spec": schema.DynamicAttribute{
						MarkdownDescription: "Fields of the object's `spec` to write at create, as an object with the CRD's camelCase keys.",
						Optional:            true,
						WriteOnly:           true,
					},
				},
			},
			"force_conflicts": schema.BoolAttribute{
				MarkdownDescription: "Take ownership of fields another field manager holds instead of failing on the conflict.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"timeouts": timeouts.Attributes(
				ctx,
				timeouts.Opts{Create: true, Update: true, Delete: true},
			),
			"wait": objectWaitAttribute(nil),
			"manifest": schema.StringAttribute{
				MarkdownDescription: "The applied object as YAML. Kept as it is by an update that changes none of `api_version`, `kind`, `name`, `namespace`, `labels`, `annotations` and `spec`.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					useStateForUnknownUnlessChanged(objectManifestInputs...),
				},
			},
			"uid": schema.StringAttribute{
				MarkdownDescription: "The object's UID.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"status": schema.DynamicAttribute{
				MarkdownDescription: "The object's `status`, as read: refreshed by every read; an update that changes what it renders from returns it fresh, any other plan carries it over unchanged.",
				Computed:            true,
				PlanModifiers: []planmodifier.Dynamic{
					useStateForUnknownUnlessChanged(objectManifestInputs...),
				},
			},
			"last_operation": lastOperationAttribute(),
		},
	}
}

func (r *objectResource) Configure(
	_ context.Context,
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
}

// resolveGVK returns the object's GVK from api_version, or from the
// installed CRDs of the named provider.
func (r *objectResource) resolveGVK(
	ctx context.Context,
	client *capi.ObjectClient,
	data *objectResourceModel,
) (k8sschema.GroupVersionKind, error) {
	if v := data.APIVersion.ValueString(); v != "" && !data.APIVersion.IsUnknown() {
		return gvkFor(v, data.Kind.ValueString()), nil
	}
	catalog, err := client.Catalog(ctx)
	if err != nil {
		return k8sschema.GroupVersionKind{}, err
	}
	if data.ProviderName.ValueString() == "" {
		return catalog.ByKind(data.Kind.ValueString())
	}
	typ, ok := providerTypeFromSchema(data.ProviderType.ValueString())
	if !ok {
		return k8sschema.GroupVersionKind{}, fmt.Errorf(
			"provider_type %q is not one of core, infrastructure, bootstrap, control_plane, ipam, addon",
			data.ProviderType.ValueString(),
		)
	}
	kinds, err := catalog.KindsOf(
		capi.ProviderKey{Type: typ, Name: data.ProviderName.ValueString()},
	)
	if err != nil {
		return k8sschema.GroupVersionKind{}, err
	}
	gvk, ok := kinds[data.Kind.ValueString()]
	if !ok {
		return k8sschema.GroupVersionKind{}, fmt.Errorf(
			"%w: provider %s/%s serves %v, not %s",
			capi.ErrKindNotFound,
			typ,
			data.ProviderName.ValueString(),
			capi.SortedKinds(kinds),
			data.Kind.ValueString(),
		)
	}
	return gvk, nil
}

// render builds the object to apply.
func (r *objectResource) render(
	ctx context.Context,
	data *objectResourceModel,
	gvk k8sschema.GroupVersionKind,
) (*unstructured.Unstructured, diag.Diagnostics) {
	var diags diag.Diagnostics
	labels, d := stringMap(ctx, data.Labels)
	diags.Append(d...)
	annotations, d := stringMap(ctx, data.Annotations)
	diags.Append(d...)
	spec, d := dynamicToMap(data.Spec)
	diags.Append(d...)
	if diags.HasError() {
		return nil, diags
	}
	obj := newObject(
		gvk,
		data.Namespace.ValueString(),
		data.Name.ValueString(),
		labels,
		annotations,
	)
	if spec != nil {
		obj.Object["spec"] = spec
	}
	return obj, diags
}

func (r *objectResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	// The seed is write-only: the plan and the state never carry it, so it
	// is read from the configuration.
	seed := types.ObjectNull(objectSeedAttrTypes())
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("seed"), &seed)...)
	if resp.Diagnostics.HasError() {
		return
	}
	runCreate(
		ctx,
		req,
		resp,
		objectLifecycle,
		func(ctx context.Context, data *objectResourceModel, diags *diag.Diagnostics) {
			r.apply(ctx, data, nil, &seed, diags)
		},
	)
}

func (r *objectResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	runUpdate(
		ctx,
		req,
		resp,
		objectLifecycle,
		func(
			ctx context.Context,
			data *objectResourceModel,
			takeOver *capi.TakeOverReport,
			diags *diag.Diagnostics,
		) {
			r.apply(ctx, data, takeOver, nil, diags)
		},
	)
}

// objectSubject names a capi_object's object for its last_operation.
func objectSubject(data *objectResourceModel) string {
	return data.Kind.ValueString() + " " +
		capi.ObjectKey(data.Namespace.ValueString(), data.Name.ValueString())
}

// apply renders, applies and waits, then fills the computed attributes. On
// create the configuration's seed is applied between the object and the
// wait, so the wait sees the object as created; an update passes none and
// never touches it.
func (r *objectResource) apply(
	ctx context.Context,
	data *objectResourceModel,
	takeOver *capi.TakeOverReport,
	seed *types.Object,
	diags *diag.Diagnostics,
) {
	client, cleanup, d := openObjectClient(ctx, data.Cluster)
	defer cleanup()
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	// The first update after an import (import_takeover.go).
	if takeOver != nil {
		client = client.WithTakeOver(takeOver)
	}
	gvk, err := r.resolveGVK(ctx, client, data)
	if err != nil {
		diags.AddError("Resolving kind", err.Error())
		return
	}
	obj, d := r.render(ctx, data, gvk)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	conditions, timeout, d := objectWaitFromModel(ctx, data.Wait, nil)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	live, d := applyAndWait(ctx, client, obj, data.ForceConflicts.ValueBool(), nil, timeout)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	if seed != nil {
		live, d = applySeed(ctx, client, obj, *seed, live)
		diags.Append(d...)
		if diags.HasError() {
			return
		}
	}
	live, d = waitForObject(ctx, client, obj, live, conditions, timeout)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	data.APIVersion = types.StringValue(gvk.GroupVersion().String())
	data.ID = types.StringValue(
		fmt.Sprintf("%s:%s/%s", gvk.Kind, obj.GetNamespace(), obj.GetName()),
	)
	data.Manifest = types.StringValue(manifestYAML(obj))
	diags.Append(r.readInto(ctx, data, live)...)
}

// applySeed server-side-applies seed.spec onto obj's object under the seed's
// own field manager, without forcing: the fields it writes stay that
// manager's (shared with a controller that later writes the same value,
// lost to one that writes another), and no later apply of `spec` removes
// them. It returns the live object after it, or live when there is no seed.
func applySeed(
	ctx context.Context,
	client *capi.ObjectClient,
	obj *unstructured.Unstructured,
	seed types.Object,
	live *unstructured.Unstructured,
) (*unstructured.Unstructured, diag.Diagnostics) {
	spec, diags := seedSpec(ctx, seed)
	if diags.HasError() || spec == nil {
		return live, diags
	}
	seedObj := newObject(obj.GroupVersionKind(), obj.GetNamespace(), obj.GetName(), nil, nil)
	seedObj.Object["spec"] = spec
	manager := client.FieldManager() + objectSeedFieldManagerSuffix
	seeded, err := client.WithFieldManager(manager).Apply(ctx, seedObj, false)
	if err != nil {
		diags.AddError(
			"Seeding "+obj.GetKind(),
			fmt.Sprintf(
				"seed.spec is applied once under %s, never forced (force_conflicts covers spec only): %s",
				manager,
				err,
			),
		)
		return live, diags
	}
	return seeded, diags
}

// seedSpec reads seed.spec as an object; nil when unset.
func seedSpec(ctx context.Context, seed types.Object) (map[string]any, diag.Diagnostics) {
	var diags diag.Diagnostics
	if seed.IsNull() || seed.IsUnknown() {
		return nil, diags
	}
	var m objectSeedModel
	diags.Append(seed.As(ctx, &m, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return nil, diags
	}
	v, d := dynamicToGo(m.Spec, "seed.spec")
	diags.Append(d...)
	if diags.HasError() || v == nil {
		return nil, diags
	}
	spec, ok := v.(map[string]any)
	if !ok {
		diags.AddAttributeError(
			path.Root("seed").AtName("spec"),
			"Invalid seed.spec",
			"seed.spec must be an object with the CRD's camelCase keys.",
		)
		return nil, diags
	}
	return spec, diags
}

// ValidateConfig refuses a field set in both spec and seed.spec: the two
// field managers would share it, and the next change to it in spec would
// conflict with the seed's manager.
func (r *objectResource) ValidateConfig(
	ctx context.Context,
	req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse,
) {
	var data objectResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() || data.Seed.IsNull() || data.Seed.IsUnknown() {
		return
	}
	var seed objectSeedModel
	if d := data.Seed.As(ctx, &seed, basetypes.ObjectAsOptions{}); d.HasError() {
		return
	}
	// Unknown values are checked at apply, once known.
	spec, specErr := goFromAttr(data.Spec)
	seeded, seedErr := goFromAttr(seed.Spec)
	specMap, specOK := spec.(map[string]any)
	seedMap, seedOK := seeded.(map[string]any)
	if specErr != nil || seedErr != nil || !specOK || !seedOK {
		return
	}
	if both := overlappingFields(specMap, seedMap, "spec"); len(both) > 0 {
		resp.Diagnostics.AddAttributeError(
			path.Root("seed").AtName("spec"),
			"Field set in both spec and seed.spec",
			fmt.Sprintf(
				"%s: a field is either applied on every update (spec) or written once at create (seed.spec), not both.",
				strings.Join(both, ", "),
			),
		)
	}
}

// overlappingFields lists, sorted, the paths under prefix that both a and b
// set: objects are compared key by key, anything else at a path both set
// (a scalar, a list) is an overlap.
func overlappingFields(a, b map[string]any, prefix string) []string {
	var out []string
	for k, av := range a {
		bv, ok := b[k]
		if !ok {
			continue
		}
		p := prefix + "." + k
		am, aMap := av.(map[string]any)
		bm, bMap := bv.(map[string]any)
		if aMap && bMap {
			out = append(out, overlappingFields(am, bm, p)...)
			continue
		}
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// readInto fills the computed attributes from a live object and, when the
// live object disagrees with the configured spec, labels or annotations,
// replaces them with the live values of the configured keys so the plan
// shows the drift.
func (r *objectResource) readInto(
	ctx context.Context,
	data *objectResourceModel,
	live *unstructured.Unstructured,
) diag.Diagnostics {
	var diags diag.Diagnostics
	data.UID = types.StringValue(string(live.GetUID()))
	status, _, _ := unstructured.NestedMap(live.Object, "status")
	st, d := dynamicFromMap(status)
	diags.Append(d...)
	data.Status = st

	labels, d := readMetadata(ctx, data.Labels, live.GetLabels())
	diags.Append(d...)
	data.Labels = labels
	annotations, d := readMetadata(ctx, data.Annotations, live.GetAnnotations())
	diags.Append(d...)
	data.Annotations = annotations

	desired, d := dynamicToMap(data.Spec)
	diags.Append(d...)
	if desired == nil {
		return diags
	}
	liveSpec, _, _ := unstructured.NestedMap(live.Object, "spec")
	if !subsetEqual(desired, liveSpec) {
		projected, d := dynamicFromMap(projectSubset(desired, liveSpec))
		diags.Append(d...)
		data.Spec = projected
	}
	return diags
}

func (r *objectResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	var data objectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The identity follows from the state, whatever the read finds.
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, objectIdentity(data.Kind, data.Namespace, data.Name))...)
	if refConnectionMissing(
		ctx,
		data.Cluster,
		"capi_object "+data.ID.ValueString(),
		&resp.Diagnostics,
	) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
		return
	}
	client, cleanup, d := openObjectClient(ctx, data.Cluster)
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	gvk := gvkFor(data.APIVersion.ValueString(), data.Kind.ValueString())
	live, found, d := readLive(
		ctx,
		client,
		gvk,
		data.Namespace.ValueString(),
		data.Name.ValueString(),
	)
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(r.readInto(ctx, &data, live)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, objectIdentity(data.Kind, data.Namespace, data.Name))...)
}

func (r *objectResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	runDelete(
		ctx,
		req,
		resp,
		objectLifecycle,
		func(ctx context.Context, data *objectResourceModel, diags *diag.Diagnostics) {
			client, cleanup, d := openObjectClient(ctx, data.Cluster)
			defer cleanup()
			diags.Append(d...)
			if d.HasError() {
				return
			}
			_, timeout, d := objectWaitFromModel(ctx, data.Wait, nil)
			diags.Append(d...)
			gvk := gvkFor(data.APIVersion.ValueString(), data.Kind.ValueString())
			diags.Append(
				deleteAndWait(
					ctx,
					client,
					gvk,
					data.Namespace.ValueString(),
					data.Name.ValueString(),
					timeout,
				)...)
		},
	)
}

// ModifyPlan keeps an update of `timeouts` alone from planning anything else
// (timeouts_only.go), and names what an import recorded that the
// configuration leaves out.
func (r *objectResource) ModifyPlan(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	keepPriorContent(ctx, req, resp)
	planTimeoutsOnly(ctx, req, resp)
	warnImportedContentLeftOut(ctx, req, resp)
}

func (r *objectResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	importedID, d := importID(ctx, req, objectImportID)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	rest, conn, err := splitImportConnection(importedID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	kind, namespace, name, ok := parseObjectImportID(rest)
	if !ok {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("Expected kind:namespace/name[@<context>], got %q.", importedID),
		)
		return
	}
	if namespace == "" {
		namespace = "default"
	}
	client, cleanup, d := openImportClient(ctx, conn, "")
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	// A kind qualified with its group (kubectl's Hardware.tinkerbell.org)
	// resolves through discovery; a bare kind through the providers' CRDs.
	var gvk k8sschema.GroupVersionKind
	if kindName, group := splitKindGroup(kind); group != "" {
		gvk, err = client.PreferredGVK(k8sschema.GroupKind{Group: group, Kind: kindName})
	} else {
		var catalog *capi.KindCatalog
		if catalog, err = client.Catalog(ctx); err == nil {
			gvk, err = catalog.ByKind(kind)
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Resolving kind", err.Error())
		return
	}
	live, err := client.Get(ctx, gvk, namespace, name)
	if errors.Is(err, capi.ErrObjectNotFound) {
		resp.Diagnostics.AddError(
			"Object not found",
			fmt.Sprintf(
				"%s %s/%s does not exist on the management cluster.",
				kind,
				namespace,
				name,
			),
		)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading object", err.Error())
		return
	}
	// Only the connection of this reference is used, so the one Cluster of
	// the namespace is name enough for an object that names none.
	clusterName := importedObjectCluster(ctx, client, live)
	if clusterName == "" {
		clusterName = soleCluster(ctx, client, namespace)
	}
	ref, d := buildClusterRef(ctx, stringOrNull(clusterName), namespace, conn)
	resp.Diagnostics.Append(d...)
	data, d := importedObjectModel(ctx, ref, gvk, live, client.FieldManager())
	resp.Diagnostics.Append(d...)
	resp.Diagnostics.Append(r.readInto(ctx, &data, live)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(markImported(ctx, resp.Private)...)
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, objectIdentity(data.Kind, data.Namespace, data.Name))...)
}

// UpgradeState turns a version-0 `cluster` name into a cluster reference.
func (r *objectResource) UpgradeState(context.Context) map[int64]resource.StateUpgrader {
	return clusterRefUpgraders()
}

// lastAppliedAnnotation is kubectl's copy of the whole object as it last
// applied it: a client's bookkeeping, credentials included, never content.
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// importedObjectModel is the state an import writes: the live object's
// identity and, of its spec, labels and annotations, the part a
// configuration states, so the first plan compares the configuration with
// the object and with nothing else on it.
//
// An import never sees the configuration, so the object's own record decides
// what that part is. Where this provider's field manager applied the object
// before (a state lost, or moved to another root), it is exactly what that
// manager owns: fields a controller or the seed wrote are not in it, and the
// configuration that applied them plans no change. An object this provider
// never applied records its whole live content, less kubectl's last-applied
// annotation: its first plan is an update either way, the one that takes the
// configured fields over, and importedContentLeftOut names what the
// configuration leaves out. Read keeps comparing what the state names. The
// seed is write-only: null in every state.
func importedObjectModel(
	ctx context.Context,
	ref types.Object,
	gvk k8sschema.GroupVersionKind,
	live *unstructured.Unstructured,
	manager string,
) (objectResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	liveSpec, _, _ := unstructured.NestedMap(live.Object, "spec")
	labels := live.GetLabels()
	annotations := map[string]string{}
	for k, v := range live.GetAnnotations() {
		if k != lastAppliedAnnotation {
			annotations[k] = v
		}
	}
	owned, applied, err := capi.OwnedBy(live, manager)
	if err != nil {
		diags.AddWarning(
			"Reading the object's field managers",
			fmt.Sprintf("The import records the whole live object instead: %s.", err),
		)
	}
	if applied && err == nil {
		liveSpec, labels, annotations = owned.Spec, owned.Labels, owned.Annotations
	}
	spec, d := dynamicFromMap(liveSpec)
	diags.Append(d...)
	return objectResourceModel{
		Cluster:  ref,
		Timeouts: timeoutsNullValue(),
		// The resolved kind, as every apply writes it: the import ID may
		// qualify the kind with its group (Hardware.tinkerbell.org), and an
		// id recorded that way differs from the one the first update returns.
		ID: types.StringValue(
			fmt.Sprintf("%s:%s/%s", gvk.Kind, live.GetNamespace(), live.GetName()),
		),
		APIVersion:     types.StringValue(gvk.GroupVersion().String()),
		Kind:           types.StringValue(gvk.Kind),
		ProviderType:   types.StringNull(),
		ProviderName:   types.StringNull(),
		Name:           types.StringValue(live.GetName()),
		Namespace:      types.StringValue(live.GetNamespace()),
		Labels:         importedMetadata(ctx, labels, &diags),
		Annotations:    importedMetadata(ctx, annotations, &diags),
		Spec:           spec,
		Seed:           types.ObjectNull(objectSeedAttrTypes()),
		ForceConflicts: types.BoolValue(false),
		Wait:           types.ObjectNull(objectWaitAttrTypes()),
		Manifest:       types.StringNull(),
		UID:            types.StringValue(string(live.GetUID())),
		Status:         types.DynamicNull(),
		LastOperation:  lastOperationNull(),
	}, diags
}

// importedMetadata is a live labels or annotations map as an import records
// it: null when the object carries none, so a configuration that sets none
// plans no change.
func importedMetadata(
	ctx context.Context,
	live map[string]string,
	diags *diag.Diagnostics,
) types.Map {
	if len(live) == 0 {
		return types.MapNull(types.StringType)
	}
	v, d := types.MapValueFrom(ctx, types.StringType, live)
	diags.Append(d...)
	return v
}

// importedLeftOutLimit caps the entries the plan warning lists.
const importedLeftOutLimit = 25

// warnImportedContentLeftOut warns, on the plans between an import and the
// first apply, about what the import recorded and the configuration does not
// set. Terraform plans those as removed, since the state has them and the
// configuration does not, but a server-side apply removes only what its own
// field manager owns: the rest stays on the object and leaves the state.
func warnImportedContentLeftOut(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() || req.Config.Raw.IsNull() {
		return
	}
	if imported, _ := importPending(ctx, req.Private); !imported {
		return
	}
	var state, config objectResourceModel
	if req.State.Get(ctx, &state).HasError() || req.Config.Get(ctx, &config).HasError() {
		return
	}
	leftOut := importedContentLeftOut(ctx, &state, &config)
	if len(leftOut) == 0 {
		return
	}
	more := ""
	if n := len(leftOut) - importedLeftOutLimit; n > 0 {
		leftOut = leftOut[:importedLeftOutLimit]
		more = fmt.Sprintf("\n  ... and %d more", n)
	}
	resp.Diagnostics.AddWarning(
		"Imported content the configuration does not set",
		fmt.Sprintf(
			"The import of %s recorded its live spec, labels and annotations. The "+
				"configuration leaves these out, so the plan shows them as removed:\n\n  %s%s\n\n"+
				"The apply removes one of them only where this provider's field manager "+
				"applied it before; every other one stays on the object as it is and is no "+
				"longer tracked. Set a field in `spec` to manage it from here.",
			objectSubject(&state),
			strings.Join(leftOut, "\n  "),
			more,
		),
	)
}

// importedContentLeftOut lists, sorted, what state holds and config does not
// set: spec fields by path (an object both set is compared key by key, a
// list or a value both set is a change the plan shows as one), label and
// annotation keys. A field seed.spec sets is the configuration's too. A part
// of the configuration that is unknown is skipped.
func importedContentLeftOut(ctx context.Context, state, config *objectResourceModel) []string {
	var out []string
	have, haveErr := goFromAttr(state.Spec)
	// An unknown anywhere in the configured spec is an error here.
	want, wantErr := goFromAttr(config.Spec)
	seeded, seedDiags := seedSpec(ctx, config.Seed)
	if haveErr == nil && wantErr == nil && !seedDiags.HasError() && !config.Spec.IsUnknown() &&
		!config.Seed.IsUnknown() {
		haveMap, _ := have.(map[string]any)
		wantMap, _ := want.(map[string]any)
		for _, p := range unsetFields(haveMap, wantMap, "spec") {
			if !fieldSet(seeded, strings.Split(strings.TrimPrefix(p, "spec."), ".")) {
				out = append(out, p)
			}
		}
	}
	for _, m := range []struct {
		name          string
		state, config types.Map
	}{
		{"labels", state.Labels, config.Labels},
		{"annotations", state.Annotations, config.Annotations},
	} {
		if m.config.IsUnknown() {
			continue
		}
		have, _ := stringMap(ctx, m.state)
		want, d := stringMap(ctx, m.config)
		if d.HasError() {
			// A value unknown until apply cannot be read as a string yet.
			continue
		}
		for k := range have {
			if _, ok := want[k]; !ok {
				out = append(out, fmt.Sprintf("%s[%q]", m.name, k))
			}
		}
	}
	slices.Sort(out)
	return out
}

// fieldSet reports whether m sets the field at path, or part of it.
func fieldSet(m map[string]any, path []string) bool {
	var v any = m
	for _, key := range path {
		mm, ok := v.(map[string]any)
		if !ok {
			return false
		}
		if v, ok = mm[key]; !ok {
			return false
		}
	}
	return true
}

// unsetFields lists the paths under prefix that have sets and want does not:
// a key want lacks, whole; an object both set, key by key.
func unsetFields(have, want map[string]any, prefix string) []string {
	var out []string
	for k, hv := range have {
		p := prefix + "." + k
		wv, ok := want[k]
		if !ok {
			out = append(out, p)
			continue
		}
		hm, hMap := hv.(map[string]any)
		wm, wMap := wv.(map[string]any)
		if hMap && wMap {
			out = append(out, unsetFields(hm, wm, p)...)
		}
	}
	return out
}

// splitKindGroup splits kubectl's Kind.group form; the group is empty for a
// bare kind.
func splitKindGroup(kind string) (string, string) {
	k, group, _ := strings.Cut(kind, ".")
	return k, group
}
