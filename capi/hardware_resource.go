// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/capi/validators"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/bmc"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var (
	_ resource.Resource                 = &hardwareResource{}
	_ resource.ResourceWithIdentity     = &hardwareResource{}
	_ resource.ResourceWithUpgradeState = &hardwareResource{}
	_ resource.ResourceWithConfigure    = &hardwareResource{}
	_ resource.ResourceWithImportState  = &hardwareResource{}
)

// The connections capi_hardware opens, as variables so tests can serve them
// from a fake cluster.
var (
	hardwareResourceClient = objectClientFor
	hardwareImportClient   = importClient
)

// NewHardwareResource returns the capi_hardware resource.
func NewHardwareResource() resource.Resource {
	return &hardwareResource{}
}

// hardwareResource is one bare-metal machine registered with Tinkerbell on
// the management cluster: its Hardware, and, with a BMC, the rufio Machine
// and the credentials Secret, which have no life without each other. It is
// the inventory entry of capi_cluster as its own resource, the way
// aws_ec2_host is a dedicated machine.
type hardwareResource struct {
	pd *providerData
	// power opens a BMC client for force delete; replaced in tests.
	power func(creds bmc.Credentials) bmc.Client
}

// hardwareResourceModel is the capi_hardware model.
type hardwareResourceModel struct {
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	Namespace types.String `tfsdk:"namespace"`
	Cluster   types.Object `tfsdk:"cluster"` // clusterRefModel
	Network   types.Object `tfsdk:"network"`
	Disk      types.Object `tfsdk:"disk"`
	BMC       types.Object `tfsdk:"bmc"`
	Labels    types.Map    `tfsdk:"labels"`
	Adopted   types.Bool   `tfsdk:"adopted"`
	Force     types.Bool   `tfsdk:"force"`
	Manifest  types.String `tfsdk:"manifest"`
	Status    types.Object `tfsdk:"status"`
	// LastOperation is lastOperationModel.
	LastOperation types.Object   `tfsdk:"last_operation"`
	Timeouts      timeouts.Value `tfsdk:"timeouts"`
}

// hardwareObservations are the capi_hardware attributes an update returns
// as planned (observations.go).
var hardwareObservations = []string{"manifest", "status"}

// hardwareStatusModel is the status block.
type hardwareStatusModel struct {
	Owner          types.String `tfsdk:"owner"`
	OwnerNamespace types.String `tfsdk:"owner_namespace"`
	Provisioned    types.Bool   `tfsdk:"provisioned"`
	AllowPXE       types.Bool   `tfsdk:"allow_pxe"`
}

func hardwareStatusAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"owner":           types.StringType,
		"owner_namespace": types.StringType,
		"provisioned":     types.BoolType,
		"allow_pxe":       types.BoolType,
	}
}

func (r *hardwareResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_hardware"
}

// IdentitySchema implements [resource.ResourceWithIdentity].
func (r *hardwareResource) IdentitySchema(
	_ context.Context,
	_ resource.IdentitySchemaRequest,
	resp *resource.IdentitySchemaResponse,
) {
	resp.IdentitySchema = namespacedIdentitySchema()
}

func (r *hardwareResource) Schema(
	ctx context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		Version:             1,
		MarkdownDescription: "One bare-metal machine registered with Tinkerbell on its cluster's management cluster: a `Hardware`, and with `bmc` a rufio `Machine` and its credentials `Secret` (`<name>-bmc-auth`), which have no life without each other. The Tinkerbell stack (tink, rufio) must serve those kinds. Delete refuses while a TinkerbellMachine owns the Hardware, naming it; `force` powers the machine off through its BMC first. Import with `namespace/name[@<context>]`.",
		Attributes: map[string]schema.Attribute{
			"timeouts": timeouts.Attributes(
				ctx,
				timeouts.Opts{Create: true, Update: true, Delete: true},
			),
			"id": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Hostname; the object names.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"namespace": schema.StringAttribute{
				MarkdownDescription: "Namespace: the one CAPT looks for Hardware in, the cluster's. Default `default`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("default"),
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"cluster": hardwareClusterAttribute(),
			"network": schema.SingleNestedAttribute{
				MarkdownDescription: "The primary interface.",
				Required:            true,
				Attributes: map[string]schema.Attribute{
					"mac_address": schema.StringAttribute{
						MarkdownDescription: "MAC address (`aa:bb:cc:dd:ee:01`); the agent ID.",
						Required:            true,
						Validators:          []validator.String{validators.MACAddressValidator()},
					},
					"ip_address": schema.StringAttribute{
						MarkdownDescription: "Address the DHCP server hands out.",
						Optional:            true,
						Validators:          []validator.String{validators.IPAddressValidator()},
					},
					"netmask": schema.StringAttribute{
						MarkdownDescription: "Netmask, dotted decimal (`255.255.0.0`).",
						Optional:            true,
						Validators:          []validator.String{validators.IPAddressValidator()},
					},
					"gateway": schema.StringAttribute{
						MarkdownDescription: "Default gateway.",
						Optional:            true,
						Validators:          []validator.String{validators.IPAddressValidator()},
					},
					"nameservers": schema.ListAttribute{
						MarkdownDescription: "DNS servers.",
						ElementType:         types.StringType,
						Optional:            true,
						Validators: []validator.List{
							listvalidator.ValueStringsAre(validators.IPAddressValidator()),
						},
					},
					"vlan_id": schema.StringAttribute{Optional: true},
				},
			},
			"disk": schema.SingleNestedAttribute{
				MarkdownDescription: "The install disk.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"device": schema.StringAttribute{
						MarkdownDescription: "Device path (`/dev/sda`).",
						Required:            true,
					},
				},
			},
			"bmc": schema.SingleNestedAttribute{
				MarkdownDescription: "Out-of-band management. Redfish with basic auth by default; Intel AMT when the port is 16992 or 16993.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"address": schema.StringAttribute{
						MarkdownDescription: "`host`, `host:port` or `scheme://host:port`.",
						Required:            true,
					},
					"username": schema.StringAttribute{Required: true},
					"password": schema.StringAttribute{Required: true, Sensitive: true},
				},
			},
			"labels": metadataMapAttribute(
				"Labels on the Hardware, which a machine template's `hardwareAffinity` selects by (`type = \"cp\"`).",
			),
			"adopted": schema.BoolAttribute{
				MarkdownDescription: "The machine already runs the cluster: mark the Hardware provisioned and keep it off PXE, so CAPT adopts the node rather than re-imaging it. Read keeps the configured value (what CAPT did is `status`); once CAPT has provisioned the Hardware itself, an apply leaves its netboot and provisioned marker to CAPT. An import records the live value.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"force": schema.BoolAttribute{
				MarkdownDescription: "On destroy, power the machine off through its BMC and delete the objects even while a TinkerbellMachine owns the Hardware.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"manifest": schema.StringAttribute{
				MarkdownDescription: "The applied objects as YAML, the Secret's credentials redacted. Kept as it is by an update that changes nothing it renders from.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					useStateForUnknownUnlessChanged(
						path.Root("name"),
						path.Root("namespace"),
						path.Root("cluster").AtName("name"),
						path.Root("network"),
						path.Root("disk"),
						path.Root("bmc"),
						path.Root("labels"),
						path.Root("adopted"),
					),
				},
			},
			"status": schema.SingleNestedAttribute{
				MarkdownDescription: "What CAPT has done with the Hardware: refreshed by every read, carried over unchanged by a plan that does not change `adopted` (which sets `provisioned` and `allow_pxe`).",
				Computed:            true,
				PlanModifiers: []planmodifier.Object{
					useStateForUnknownUnlessChanged(path.Root("adopted")),
				},
				Attributes: map[string]schema.Attribute{
					"owner": schema.StringAttribute{
						MarkdownDescription: "The TinkerbellMachine that claimed it, if any.",
						Computed:            true,
					},
					"owner_namespace": schema.StringAttribute{Computed: true},
					"provisioned": schema.BoolAttribute{
						MarkdownDescription: "The provisioning workflow ran (or `adopted` set it).",
						Computed:            true,
					},
					"allow_pxe": schema.BoolAttribute{Computed: true},
				},
			},
			"last_operation": lastOperationAttribute(),
		},
	}
}

func (r *hardwareResource) Configure(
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
	if r.power == nil {
		r.power = func(creds bmc.Credentials) bmc.Client {
			return bmc.New(creds, log.New(os.Stderr, "[bmc] ", log.LstdFlags))
		}
	}
}

// --- model conversion ---

// machine converts the model to the inventory machine the renderer takes.
func (r *hardwareResource) machine(
	ctx context.Context,
	data *hardwareResourceModel,
) (capi.InventoryMachine, diag.Diagnostics) {
	var diags diag.Diagnostics
	m := capi.InventoryMachine{Hostname: data.Name.ValueString()}
	if !data.Network.IsNull() && !data.Network.IsUnknown() {
		var n networkModel
		diags.Append(data.Network.As(ctx, &n, basetypes.ObjectAsOptions{})...)
		m.IP, m.Netmask, m.Gateway, m.MAC, m.VLANID = n.IPAddress.ValueString(), n.Netmask.ValueString(), n.Gateway.ValueString(), n.MACAddress.ValueString(), n.VLANID.ValueString()
		ns, d := stringList(ctx, n.Nameservers)
		diags.Append(d...)
		m.Nameservers = ns
	}
	if !data.Disk.IsNull() && !data.Disk.IsUnknown() {
		var d diskModel
		diags.Append(data.Disk.As(ctx, &d, basetypes.ObjectAsOptions{})...)
		m.Disk = d.Device.ValueString()
	}
	if !data.BMC.IsNull() && !data.BMC.IsUnknown() {
		var b bmcModel
		diags.Append(data.BMC.As(ctx, &b, basetypes.ObjectAsOptions{})...)
		m.BMC = &capi.InventoryBMC{
			Address:  b.Address.ValueString(),
			Username: b.Username.ValueString(),
			Password: b.Password.ValueString(),
		}
	}
	labels, d := stringMap(ctx, data.Labels)
	diags.Append(d...)
	m.Labels = labels
	return m, diags
}

// hardwareFacts is what a live Hardware (and its BMC objects) report.
type hardwareFacts struct {
	Cluster        string
	IP, Netmask    string
	Gateway, MAC   string
	Nameservers    []string
	VLANID         string
	Disk           string
	Labels         map[string]string
	Owner          string
	OwnerNamespace string
	Provisioned    bool
	// AllowPXE is netboot.allowPXE, true when the object carries none;
	// PXE is the field as carried, nil when absent.
	AllowPXE bool
	PXE      *bool
	Adopted  bool
}

// readHardware flattens a Hardware object.
func readHardware(hw *unstructured.Unstructured) hardwareFacts {
	f := hardwareFacts{Labels: map[string]string{}, AllowPXE: true}
	for k, v := range hw.GetLabels() {
		switch k {
		case clusterNameLabel:
			f.Cluster = v
		case capi.HardwareOwnerNameLabel:
			f.Owner = v
		case capi.HardwareOwnerNamespaceLabel:
			f.OwnerNamespace = v
		default:
			f.Labels[k] = v
		}
	}
	_, f.Provisioned = hw.GetAnnotations()[capi.HardwareProvisionedAnnotation]
	ifaces, _, _ := unstructured.NestedSlice(hw.Object, "spec", "interfaces")
	if len(ifaces) > 0 {
		if iface, ok := ifaces[0].(map[string]any); ok {
			f.MAC, _, _ = unstructured.NestedString(iface, "dhcp", "mac")
			f.IP, _, _ = unstructured.NestedString(iface, "dhcp", "ip", "address")
			f.Netmask, _, _ = unstructured.NestedString(iface, "dhcp", "ip", "netmask")
			f.Gateway, _, _ = unstructured.NestedString(iface, "dhcp", "ip", "gateway")
			f.Nameservers, _, _ = unstructured.NestedStringSlice(iface, "dhcp", "name_servers")
			f.VLANID, _, _ = unstructured.NestedString(iface, "dhcp", "vlan_id")
			if allow, ok, _ := unstructured.NestedBool(iface, "netboot", "allowPXE"); ok {
				f.AllowPXE, f.PXE = allow, &allow
			}
		}
	}
	disks, _, _ := unstructured.NestedSlice(hw.Object, "spec", "disks")
	if len(disks) > 0 {
		if d, ok := disks[0].(map[string]any); ok {
			f.Disk, _ = d["device"].(string)
		}
	}
	f.Adopted = f.Provisioned && !f.AllowPXE
	return f
}

// setFromLive writes the configured attributes from the live objects. Only
// the labels the configuration names are compared, and `adopted` stays the
// configuration's: CAPT provisioning the Hardware is a fact `status`
// reports, not a change of intent to plan (ImportState records the live
// value before calling, since an import has no configured intent).
func (r *hardwareResource) setFromLive(
	ctx context.Context,
	data *hardwareResourceModel,
	f hardwareFacts,
	bmcLive *bmcModel,
) diag.Diagnostics {
	var diags diag.Diagnostics
	var n networkModel
	if !data.Network.IsNull() {
		diags.Append(data.Network.As(ctx, &n, basetypes.ObjectAsOptions{})...)
	}
	n.MACAddress = types.StringValue(f.MAC)
	n.IPAddress, n.Netmask, n.Gateway, n.VLANID = keepString(
		n.IPAddress,
		f.IP,
	), keepString(
		n.Netmask,
		f.Netmask,
	), keepString(
		n.Gateway,
		f.Gateway,
	), keepString(
		n.VLANID,
		f.VLANID,
	)
	n.Nameservers = types.ListNull(types.StringType)
	if len(f.Nameservers) > 0 {
		v, d := types.ListValueFrom(ctx, types.StringType, f.Nameservers)
		diags.Append(d...)
		n.Nameservers = v
	}
	nv, d := types.ObjectValueFrom(ctx, networkAttrTypes(), n)
	diags.Append(d...)
	data.Network = nv
	data.Disk = types.ObjectNull(diskAttrTypes())
	if f.Disk != "" {
		dv, d := types.ObjectValueFrom(
			ctx,
			diskAttrTypes(),
			diskModel{Device: types.StringValue(f.Disk)},
		)
		diags.Append(d...)
		data.Disk = dv
	}
	if bmcLive != nil {
		bv, d := types.ObjectValueFrom(ctx, bmcAttrTypes(), *bmcLive)
		diags.Append(d...)
		data.BMC = bv
	} else {
		data.BMC = types.ObjectNull(bmcAttrTypes())
	}
	lv, d := readMetadata(ctx, data.Labels, f.Labels)
	diags.Append(d...)
	data.Labels = lv
	st, d := types.ObjectValueFrom(ctx, hardwareStatusAttrTypes(), hardwareStatusModel{
		Owner: stringOrNull(
			f.Owner,
		),
		OwnerNamespace: stringOrNull(f.OwnerNamespace),
		Provisioned:    types.BoolValue(f.Provisioned),
		AllowPXE:       types.BoolValue(f.AllowPXE),
	})
	diags.Append(d...)
	data.Status = st
	return diags
}

// readBMC reads the rufio Machine and the credentials Secret back.
func (r *hardwareResource) readBMC(
	ctx context.Context,
	client *capi.ObjectClient,
	namespace, name string,
) (*bmcModel, error) {
	machine, err := client.Get(
		ctx,
		gvkFor(capi.RufioMachineAPIVersion, capi.RufioMachineKind),
		namespace,
		name,
	)
	if errors.Is(err, capi.ErrObjectNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	host, _, _ := unstructured.NestedString(machine.Object, "spec", "connection", "host")
	address := host
	if port, ok, _ := unstructured.NestedInt64(
		machine.Object,
		"spec",
		"connection",
		"port",
	); ok &&
		port > 0 {
		address = fmt.Sprintf("%s:%d", host, port)
	}
	out := &bmcModel{
		Address:  types.StringValue(address),
		Username: types.StringNull(),
		Password: types.StringNull(),
	}
	secret, err := client.Get(ctx, capi.SecretGVK, namespace, capi.BMCSecretName(name))
	if err != nil && !errors.Is(err, capi.ErrObjectNotFound) {
		return nil, err
	}
	if secret != nil {
		data, _, _ := unstructured.NestedStringMap(secret.Object, "data")
		if u, err := base64.StdEncoding.DecodeString(data["username"]); err == nil {
			out.Username = types.StringValue(string(u))
		}
		if p, err := base64.StdEncoding.DecodeString(data["password"]); err == nil {
			out.Password = types.StringValue(string(p))
		}
	}
	return out, nil
}

// addressesMatch reports whether a configured BMC address names the same
// endpoint as the live one, which carries only host and port.
func addressesMatch(configured, live string) bool {
	trim := func(s string) string {
		if i := strings.Index(s, "://"); i >= 0 {
			s = s[i+3:]
		}
		return strings.TrimSuffix(strings.TrimSpace(s), "/")
	}
	return trim(configured) == trim(live)
}

// --- CRUD ---

func (r *hardwareResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data hardwareResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, op := startOperation(ctx, operationCreate)
	op.subject = "Hardware " + capi.ObjectKey(data.Namespace.ValueString(), data.Name.ValueString())

	createTimeout, timeoutDiags := data.Timeouts.Create(ctx, defaultTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	r.apply(ctx, &data, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	lo, d := op.value(ctx, "", resp.Diagnostics)
	resp.Diagnostics.Append(d...)
	data.LastOperation = lo
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, namespacedIdentity(data.Namespace, data.Name))...)
}

func (r *hardwareResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var data, prior hardwareResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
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
	op.subject = "Hardware " + capi.ObjectKey(data.Namespace.ValueString(), data.Name.ValueString())
	defer op.finishFailedUpdate(ctx, req, resp)

	updateTimeout, timeoutDiags := data.Timeouts.Update(ctx, defaultTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()
	r.apply(ctx, &data, takeOver, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if takeOver != nil {
		addTakeOverWarning(ctx, &resp.Diagnostics, takeOver.Summary())
		resp.Diagnostics.Append(clearImportMarker(ctx, resp.Private)...)
	}
	// A BMC removed from the configuration takes its objects with it.
	if data.BMC.IsNull() && !prior.BMC.IsNull() {
		client, cleanup, d := hardwareResourceClient(ctx, data.Cluster)
		defer cleanup()
		resp.Diagnostics.Append(d...)
		if !d.HasError() {
			r.deleteBMC(
				ctx,
				client,
				data.Namespace.ValueString(),
				data.Name.ValueString(),
				&resp.Diagnostics,
			)
			if !resp.Diagnostics.HasError() {
				capi.OperationFrom(ctx).Eventf(
					capi.EventNormal,
					"BMCRemoved",
					"bmc left the configuration: rufio Machine %s and Secret %s deleted",
					data.Name.ValueString(),
					capi.BMCSecretName(data.Name.ValueString()),
				)
			}
		}
	}
	if resp.Diagnostics.HasError() {
		// finishFailedUpdate records the failure into the prior state.
		return
	}
	lo, d := op.value(ctx, "", resp.Diagnostics)
	resp.Diagnostics.Append(d...)
	data.LastOperation = lo
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(
		keepPlannedObservations(ctx, req.Plan, &resp.State, hardwareObservations...)...)
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, namespacedIdentity(data.Namespace, data.Name))...)
}

func (r *hardwareResource) apply(
	ctx context.Context,
	data *hardwareResourceModel,
	takeOver *capi.TakeOverReport,
	diags *diag.Diagnostics,
) {
	client, cleanup, d := hardwareResourceClient(ctx, data.Cluster)
	defer cleanup()
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	// The first update after an import (import_takeover.go).
	if takeOver != nil {
		client = client.WithTakeOver(takeOver)
	}
	m, d := r.machine(ctx, data)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	netboot, d := r.netboot(ctx, client, data)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	objs, err := capi.HardwareObjects(
		data.Namespace.ValueString(),
		clusterRefName(ctx, data.Cluster),
		m,
		netboot,
	)
	if err != nil {
		diags.AddError("Invalid hardware", err.Error())
		return
	}
	var manifest []string
	for i := range objs {
		obj := &objs[i]
		if _, err := client.Apply(ctx, obj, false); err != nil {
			diags.AddError("Applying "+obj.GetKind()+" "+obj.GetName(), err.Error())
			return
		}
		shown := obj.DeepCopy()
		if shown.GetKind() == "Secret" {
			shown.Object["data"] = map[string]any{
				"username": "(redacted)",
				"password": "(redacted)",
			}
		}
		manifest = append(manifest, manifestYAML(shown))
	}
	data.ID = types.StringValue(
		fmt.Sprintf("%s/%s", data.Namespace.ValueString(), data.Name.ValueString()),
	)
	data.Manifest = types.StringValue(strings.Join(manifest, "---\n"))
	hw := &objs[len(objs)-1]
	live, err := client.Get(ctx, hw.GroupVersionKind(), hw.GetNamespace(), hw.GetName())
	if err != nil {
		diags.AddError("Reading Hardware", err.Error())
		return
	}
	f := readHardware(live)
	st, d := types.ObjectValueFrom(ctx, hardwareStatusAttrTypes(), hardwareStatusModel{
		Owner: stringOrNull(
			f.Owner,
		),
		OwnerNamespace: stringOrNull(f.OwnerNamespace),
		Provisioned:    types.BoolValue(f.Provisioned),
		AllowPXE:       types.BoolValue(f.AllowPXE),
	})
	diags.Append(d...)
	data.Status = st
}

// netboot decides how the Hardware's netboot is rendered: as `adopted` says,
// unless CAPT has provisioned the machine itself (the live Hardware carries
// its annotation) and the configuration does not claim it adopted, in which
// case the netboot flag and the marker are CAPT's (capi.NetbootProvisioned):
// re-applying `allowPXE: true` would conflict with the interface list CAPT
// took over or, forced, put a running node back on PXE.
func (r *hardwareResource) netboot(
	ctx context.Context,
	client *capi.ObjectClient,
	data *hardwareResourceModel,
) (capi.HardwareNetboot, diag.Diagnostics) {
	if data.Adopted.ValueBool() {
		return capi.NetbootAdopted(), nil
	}
	live, found, diags := readLive(
		ctx,
		client,
		gvkFor(capi.HardwareAPIVersion, capi.HardwareKind),
		data.Namespace.ValueString(),
		data.Name.ValueString(),
	)
	if diags.HasError() || !found {
		return capi.NetbootAllowed(), diags
	}
	if f := readHardware(live); f.Provisioned {
		return capi.NetbootProvisioned(f.PXE), diags
	}
	return capi.NetbootAllowed(), diags
}

func (r *hardwareResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	var data hardwareResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The identity follows from the state, whatever the read finds.
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, namespacedIdentity(data.Namespace, data.Name))...)
	if refConnectionMissing(
		ctx,
		data.Cluster,
		"capi_hardware "+data.ID.ValueString(),
		&resp.Diagnostics,
	) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
		return
	}
	client, cleanup, d := hardwareResourceClient(ctx, data.Cluster)
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	namespace, name := data.Namespace.ValueString(), data.Name.ValueString()
	hw, found, d := readLive(
		ctx,
		client,
		gvkFor(capi.HardwareAPIVersion, capi.HardwareKind),
		namespace,
		name,
	)
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	bmcLive, err := r.readBMC(ctx, client, namespace, name)
	if err != nil {
		resp.Diagnostics.AddError("Reading BMC objects", err.Error())
		return
	}
	// Keep the configured address form when it names the live endpoint.
	if bmcLive != nil && !data.BMC.IsNull() {
		var configured bmcModel
		resp.Diagnostics.Append(data.BMC.As(ctx, &configured, basetypes.ObjectAsOptions{})...)
		if addressesMatch(configured.Address.ValueString(), bmcLive.Address.ValueString()) {
			bmcLive.Address = configured.Address
		}
	}
	resp.Diagnostics.Append(r.setFromLive(ctx, &data, readHardware(hw), bmcLive)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, namespacedIdentity(data.Namespace, data.Name))...)
}

func (r *hardwareResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data hardwareResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	deleteTimeout, timeoutDiags := data.Timeouts.Delete(ctx, defaultTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()
	client, cleanup, d := hardwareResourceClient(ctx, data.Cluster)
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	namespace, name := data.Namespace.ValueString(), data.Name.ValueString()
	hwGVK := gvkFor(capi.HardwareAPIVersion, capi.HardwareKind)
	hw, found, d := readLive(ctx, client, hwGVK, namespace, name)
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	if found {
		f := readHardware(hw)
		if f.Owner != "" {
			if !data.Force.ValueBool() {
				resp.Diagnostics.AddError(
					"Hardware in use",
					fmt.Sprintf(
						"Hardware %s/%s is owned by TinkerbellMachine %s/%s. Delete that machine's node group first, or set force = true to power the machine off and delete anyway.",
						namespace,
						name,
						f.OwnerNamespace,
						f.Owner,
					),
				)
				return
			}
			if !data.BMC.IsNull() {
				var b bmcModel
				resp.Diagnostics.Append(data.BMC.As(ctx, &b, basetypes.ObjectAsOptions{})...)
				if err := r.power(bmc.Credentials{Address: b.Address.ValueString(), Username: b.Username.ValueString(), Password: b.Password.ValueString()}).
					PowerOff(ctx); err != nil {
					resp.Diagnostics.AddError("Powering off "+name, err.Error())
					return
				}
			}
		}
		resp.Diagnostics.Append(
			deleteAndWait(ctx, client, hwGVK, namespace, name, 2*time.Minute)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	r.deleteBMC(ctx, client, namespace, name, &resp.Diagnostics)
}

// deleteBMC removes the rufio Machine and the credentials Secret.
func (r *hardwareResource) deleteBMC(
	ctx context.Context,
	client *capi.ObjectClient,
	namespace, name string,
	diags *diag.Diagnostics,
) {
	if err := client.Delete(
		ctx,
		gvkFor(capi.RufioMachineAPIVersion, capi.RufioMachineKind),
		namespace,
		name,
	); err != nil {
		diags.AddError("Deleting rufio Machine "+name, err.Error())
	}
	if err := client.Delete(ctx, capi.SecretGVK, namespace, capi.BMCSecretName(name)); err != nil {
		diags.AddError("Deleting Secret "+capi.BMCSecretName(name), err.Error())
	}
}

// ImportState takes `namespace/name`.
func (r *hardwareResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	importedID, d := importID(ctx, req, namespacedImportID)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	rest, conn, err := splitImportConnection(importedID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	parts := strings.Split(strings.TrimSpace(rest), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("Expected namespace/name, got %q.", importedID),
		)
		return
	}
	client, cleanup, d := hardwareImportClient(ctx, conn, "")
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	hw, err := client.Get(
		ctx,
		gvkFor(capi.HardwareAPIVersion, capi.HardwareKind),
		parts[0],
		parts[1],
	)
	if err != nil {
		resp.Diagnostics.AddError("Hardware not found", err.Error())
		return
	}
	bmcLive, err := r.readBMC(ctx, client, parts[0], parts[1])
	if err != nil {
		resp.Diagnostics.AddError("Reading BMC objects", err.Error())
		return
	}
	f := readHardware(hw)
	clusterName := types.StringNull()
	if f.Cluster != "" {
		clusterName = types.StringValue(f.Cluster)
	}
	ref, d := buildClusterRef(ctx, clusterName, parts[0], conn)
	resp.Diagnostics.Append(d...)
	data := hardwareResourceModel{
		Timeouts: timeoutsNullValue(),
		ID: types.StringValue(
			strings.TrimSpace(rest),
		),
		Name:      types.StringValue(parts[1]),
		Namespace: types.StringValue(parts[0]),
		Cluster:   ref,
		Network:   types.ObjectNull(networkAttrTypes()),
		Disk:      types.ObjectNull(diskAttrTypes()),
		BMC:       types.ObjectNull(bmcAttrTypes()),
		// An import has no configured intent: what is live is recorded.
		Adopted:       types.BoolValue(f.Adopted),
		Force:         types.BoolValue(false),
		Manifest:      types.StringNull(),
		LastOperation: lastOperationNull(),
	}
	labels, d := types.MapValueFrom(ctx, types.StringType, f.Labels)
	resp.Diagnostics.Append(d...)
	data.Labels = labels
	resp.Diagnostics.Append(r.setFromLive(ctx, &data, f, bmcLive)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(markImported(ctx, resp.Private)...)
	resp.Diagnostics.Append(
		setIdentity(ctx, resp.Identity, namespacedIdentity(data.Namespace, data.Name))...)
}

// UpgradeState turns a version-0 `cluster` name into a cluster reference.
func (r *hardwareResource) UpgradeState(context.Context) map[int64]resource.StateUpgrader {
	return clusterRefUpgraders()
}

// hardwareClusterAttribute is the machine's cluster reference: the
// connection to its management cluster, and the name stamped as the
// `cluster.x-k8s.io/cluster-name` label, which changes in place.
func hardwareClusterAttribute() schema.SingleNestedAttribute {
	a := clusterRefInputAttribute(
		"The cluster the machine belongs to: its name is stamped as the `cluster.x-k8s.io/cluster-name` label, and the Hardware lives on its management cluster.",
	)
	a.PlanModifiers = nil
	return a
}
