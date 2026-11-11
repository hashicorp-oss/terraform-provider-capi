// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/bmc"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/coreos"
)

const testFCOSSHA256 = "c08323ea851e56bb65f5700e51a07f78a049165cea32b26642a7cea5dc2a6ac8"

// coreosParts are the nested objects of a coreos block, mutable before the
// block is built.
type coreosParts struct {
	bs    *managementBootstrapModel
	c     *coreosModel
	iso   *coreosISOModel
	k3s   *coreosK3sModel
	serve *coreosServeModel
}

func stringListValue(t *testing.T, ctx context.Context, values ...string) types.List {
	t.Helper()
	l, d := types.ListValueFrom(ctx, types.StringType, values)
	if d.HasError() {
		t.Fatal(d)
	}
	return l
}

// coreosData builds a self-managed Tinkerbell cluster bootstrapped from a
// CoreOS live node on the "nuc" inventory machine. mutate runs before the
// nested objects are built; a nil k3s or serve leaves that object null,
// withCoreOS false leaves the whole coreos block out.
func coreosData(
	ctx context.Context,
	t *testing.T,
	withCoreOS bool,
	mutate func(p *coreosParts),
) *clusterResourceModel {
	t.Helper()
	p := &coreosParts{
		bs: &managementBootstrapModel{
			Kind:      types.ObjectNull(kindBootstrapAttrTypes()),
			Type:      types.StringValue("coreos"),
			Machine:   types.StringValue("nuc"),
			OnFailure: types.StringNull(),
			Boot:      types.ObjectNull(bootAttrTypes()),
			Kairos:    types.ObjectNull(kairosAttrTypes()),
			CoreOS:    types.ObjectNull(coreosAttrTypes()),
			Addons:    types.ObjectNull(bootstrapAddonsAttrTypes()),
		},
		c: &coreosModel{
			ISO:        types.ObjectNull(coreosISOAttrTypes()),
			Address:    types.StringNull(),
			K3s:        types.ObjectNull(coreosK3sAttrTypes()),
			Ignition:   types.StringNull(),
			KernelArgs: types.ListNull(types.StringType),
			Serve:      types.ObjectNull(coreosServeAttrTypes()),
			Upload:     types.BoolNull(),
			Workloads:  nullWorkloads(),
		},
		iso: &coreosISOModel{
			URL:    types.StringValue("https://builds.example/fcos-live.iso"),
			SHA256: types.StringValue(testFCOSSHA256),
			Output: types.StringNull(),
		},
		serve: &coreosServeModel{
			Listen: types.StringValue("0.0.0.0:8087"),
			URL:    types.StringValue("http://10.0.0.2:8087"),
		},
	}
	if mutate != nil {
		mutate(p)
	}
	if withCoreOS {
		if p.iso != nil {
			p.c.ISO = mustObject(t, ctx, coreosISOAttrTypes(), *p.iso)
		}
		if p.k3s != nil {
			p.c.K3s = mustObject(t, ctx, coreosK3sAttrTypes(), *p.k3s)
		}
		if p.serve != nil {
			p.c.Serve = mustObject(t, ctx, coreosServeAttrTypes(), *p.serve)
		}
		p.bs.CoreOS = mustObject(t, ctx, coreosAttrTypes(), *p.c)
	}
	return tinkerbellTestData(
		ctx,
		t,
		mustObject(t, ctx, managementBootstrapAttrTypes(), *p.bs),
		kairosMachines,
	)
}

func TestClusterResource_Schema_CoreOS(t *testing.T) {
	resp := &resource.SchemaResponse{}
	NewClusterResource().Schema(context.Background(), resource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	mgmt, _ := resp.Schema.Attributes["management"].(schema.SingleNestedAttribute)
	bs, _ := mgmt.Attributes["bootstrap"].(schema.SingleNestedAttribute)
	typ, _ := bs.Attributes["type"].(schema.StringAttribute)
	if !strings.Contains(typ.MarkdownDescription, "`coreos`") || len(typ.Validators) == 0 {
		t.Error("management.bootstrap.type must offer coreos")
	}
	c, ok := bs.Attributes["coreos"].(schema.SingleNestedAttribute)
	if !ok || !c.Optional {
		t.Fatal("management.bootstrap.coreos must be an optional SingleNestedAttribute")
	}
	iso, ok := c.Attributes["iso"].(schema.SingleNestedAttribute)
	if !ok || !iso.Required {
		t.Fatal("coreos.iso must be a required SingleNestedAttribute")
	}
	if url, _ := iso.Attributes["url"].(schema.StringAttribute); !url.Required {
		t.Error("coreos.iso.url must be required")
	}
	for _, name := range []string{"sha256", "output"} {
		if a, _ := iso.Attributes[name].(schema.StringAttribute); !a.Optional {
			t.Errorf("coreos.iso.%s must be optional", name)
		}
	}
	if a, _ := iso.Attributes["sha256"].(schema.StringAttribute); len(a.Validators) == 0 {
		t.Error("coreos.iso.sha256 is validated on its own")
	}
	serve, ok := c.Attributes["serve"].(schema.SingleNestedAttribute)
	if !ok || serve.Required {
		t.Fatal("coreos.serve must be an optional SingleNestedAttribute (AMT needs none)")
	}
	for _, name := range []string{"listen", "url"} {
		if a, _ := serve.Attributes[name].(schema.StringAttribute); !a.Required ||
			len(a.Validators) == 0 {
			t.Errorf("coreos.serve.%s must be required and validated", name)
		}
	}
	upload, ok := c.Attributes["upload"].(schema.BoolAttribute)
	if !ok || !upload.Optional || upload.Computed ||
		!strings.Contains(upload.MarkdownDescription, "TransferMethod = Upload") ||
		!strings.Contains(upload.MarkdownDescription, "CA keys") ||
		!strings.Contains(upload.MarkdownDescription, "EjectMedia") {
		t.Error(
			"coreos.upload must be an optional bool describing the upload, the keys and the eject",
		)
	}
	k3s, ok := c.Attributes["k3s"].(schema.SingleNestedAttribute)
	if !ok {
		t.Fatal("coreos.k3s must be a SingleNestedAttribute")
	}
	for _, name := range []string{"url", "sha256", "args"} {
		if _, ok := k3s.Attributes[name]; !ok {
			t.Errorf("coreos.k3s lacks %q", name)
		}
	}
	for _, name := range []string{"address", "ignition", "kernel_args", "workloads"} {
		if _, ok := c.Attributes[name]; !ok {
			t.Errorf("coreos lacks %q", name)
		}
	}
	if ign, _ := c.Attributes["ignition"].(schema.StringAttribute); len(ign.Validators) == 0 {
		t.Error("coreos.ignition is validated on its own")
	}
	if _, ok := c.Attributes["workloads"].(schema.ListNestedAttribute); !ok {
		t.Error("coreos.workloads must be a ListNestedAttribute")
	}
}

func TestBuildCoreOSBootstrapConfig(t *testing.T) {
	ctx := context.Background()
	extra := `{"ignition":{"version":"3.4.0"}}`
	data := coreosData(ctx, t, true, func(p *coreosParts) {
		p.bs.Boot = mustObject(t, ctx, bootAttrTypes(), bootModel{
			Method:   types.StringValue("virtual_media"),
			Timeout:  types.StringValue("10m"),
			Attempts: types.Int64Value(2),
			Device:   types.StringValue("usb"),
		})
		p.bs.Addons = mustObject(t, ctx, bootstrapAddonsAttrTypes(), testAddonsModel(
			ctx,
			t,
			nil,
			[]helmReleaseModel{helmRel("tinkerbell", "tink", "oci://x/tinkerbell", "5m", "")},
			nil,
		))
		p.iso.Output = types.StringValue("/tmp/bootstrap.iso")
		p.k3s = &coreosK3sModel{
			URL:    types.StringValue("https://mirror.example/k3s"),
			SHA256: types.StringValue(strings.Repeat("ab", 32)),
			Args:   stringListValue(t, ctx, "--node-label=role=bootstrap"),
		}
		p.c.Ignition = types.StringValue(extra)
		p.c.KernelArgs = stringListValue(t, ctx, "console=ttyS0,115200n8")
	})
	cfg, diags := buildCoreOSBootstrapConfig(ctx, data)
	if diags.HasError() {
		t.Fatalf("diags: %v", diags)
	}
	if cfg.Machine.Hostname != "nuc" || cfg.Machine.Address != "10.0.0.50" ||
		cfg.Machine.BMC.Address != "10.0.1.50" {
		t.Errorf("machine = %+v", cfg.Machine)
	}
	if cfg.ISO != (coreos.ISO{
		URL:    "https://builds.example/fcos-live.iso",
		SHA256: testFCOSSHA256,
		Output: "/tmp/bootstrap.iso",
	}) {
		t.Errorf("iso = %+v", cfg.ISO)
	}
	if cfg.K3s.URL != "https://mirror.example/k3s" ||
		!reflect.DeepEqual(cfg.K3s.Args, []string{"--node-label=role=bootstrap"}) {
		t.Errorf("k3s = %+v", cfg.K3s)
	}
	if cfg.Ignition != extra ||
		!reflect.DeepEqual(cfg.KernelArgs, []string{"console=ttyS0,115200n8"}) {
		t.Errorf("ignition %q, kernel args %v", cfg.Ignition, cfg.KernelArgs)
	}
	if cfg.Serve != (coreos.Serve{Listen: "0.0.0.0:8087", URL: "http://10.0.0.2:8087"}) ||
		cfg.Upload {
		t.Errorf("serve = %+v, upload = %v", cfg.Serve, cfg.Upload)
	}
	if cfg.Boot.Method != bmc.BootMethodVirtualMedia || cfg.Boot.Attempts != 2 ||
		cfg.Boot.Device != bmc.BootDeviceUSB || cfg.Boot.Timeout.Minutes() != 10 {
		t.Errorf("boot = %+v", cfg.Boot)
	}
	if len(cfg.Addons.Helm) != 1 || cfg.Addons.Helm[0].Name != "tinkerbell" {
		t.Errorf("addons = %+v", cfg.Addons)
	}
	if cfg.Secrets != nil {
		t.Errorf("a fresh create has no PKI yet: %v", cfg.Secrets)
	}

	// The address override wins; the PKI persisted in provider_secrets
	// reaches the bootstrapper, and nothing else does.
	data = coreosData(ctx, t, true, func(p *coreosParts) {
		p.c.Address = types.StringValue("10.0.0.51")
		p.serve = nil
	})
	data.ProviderSecrets, _ = providerSecretsToDynamic(ctx, map[string]string{
		"coreos/server-ca.crt": "ca",
		"bm-ca/tls.crt":        "root",
	})
	cfg, diags = buildCoreOSBootstrapConfig(ctx, data)
	if diags.HasError() || cfg.Machine.Address != "10.0.0.51" || cfg.Serve != (coreos.Serve{}) {
		t.Errorf("address override, no serve: %+v %v", cfg, diags)
	}
	if !reflect.DeepEqual(cfg.Secrets, map[string]string{"coreos/server-ca.crt": "ca"}) {
		t.Errorf("secrets = %v", cfg.Secrets)
	}

	upload := coreosData(ctx, t, true, func(p *coreosParts) {
		p.serve = nil
		p.c.Upload = types.BoolValue(true)
	})
	cfg, diags = buildCoreOSBootstrapConfig(ctx, upload)
	if diags.HasError() || !cfg.Upload || cfg.Serve != (coreos.Serve{}) {
		t.Errorf("upload: %+v %v", cfg, diags)
	}

	kind := tinkerbellTestData(ctx, t, buildTestBootstrap(ctx, t, "kind"), nil)
	if cfg, diags := buildCoreOSBootstrapConfig(ctx, kind); cfg != nil || diags.HasError() {
		t.Errorf("a kind bootstrap must yield no coreos config: %+v %v", cfg, diags)
	}
	if cfg, diags := buildKairosBootstrapConfig(ctx, coreosData(ctx, t, true, nil)); cfg != nil ||
		diags.HasError() {
		t.Errorf("a coreos bootstrap must yield no kairos config: %+v %v", cfg, diags)
	}
}

func TestValidateManagementBootstrap_CoreOS(t *testing.T) {
	ctx := context.Background()
	if diags := runValidate(t, coreosData(ctx, t, true, nil)); diags.HasError() {
		t.Fatalf("a well-formed coreos bootstrap must validate: %v", diags)
	}
	noServe := coreosData(ctx, t, true, func(p *coreosParts) { p.serve = nil })
	if diags := runValidate(t, noServe); diags.HasError() {
		t.Errorf("serve is checked at boot (an AMT BMC needs none): %v", diags)
	}
	for _, upload := range []types.Bool{types.BoolValue(true), types.BoolValue(false)} {
		alone := coreosData(ctx, t, true, func(p *coreosParts) {
			p.serve = nil
			p.c.Upload = upload
		})
		if diags := runValidate(t, alone); diags.HasError() {
			t.Errorf("upload = %v without serve: %v", upload, diags)
		}
	}
	serveAndNoUpload := coreosData(ctx, t, true, func(p *coreosParts) {
		p.c.Upload = types.BoolValue(false)
	})
	if diags := runValidate(t, serveAndNoUpload); diags.HasError() {
		t.Errorf("serve with upload = false: %v", diags)
	}
	assertErrorContains(
		t,
		runValidate(t, coreosData(ctx, t, true, func(p *coreosParts) {
			p.c.Upload = types.BoolValue(true)
		})),
		"coreos.serve and upload = true are exclusive",
	)
	localISO := coreosData(ctx, t, true, func(p *coreosParts) {
		p.iso.URL = types.StringValue("/srv/fcos-live.iso")
		p.iso.SHA256 = types.StringNull()
	})
	if diags := runValidate(t, localISO); diags.HasError() {
		t.Errorf("a local ISO needs no sha256: %v", diags)
	}

	assertErrorContains(
		t,
		runValidate(t, coreosData(ctx, t, false, nil)),
		"management.bootstrap.coreos is required",
	)
	assertErrorContains(
		t,
		runValidate(t, coreosData(ctx, t, true, func(p *coreosParts) { p.iso = nil })),
		"management.bootstrap.coreos.iso is required",
	)
	assertErrorContains(
		t,
		runValidate(t, coreosData(ctx, t, true, func(p *coreosParts) {
			p.iso.SHA256 = types.StringNull()
		})),
		"iso.sha256 is required for an http(s) iso.url",
	)
	assertErrorContains(
		t,
		runValidate(t, coreosData(ctx, t, true, func(p *coreosParts) {
			p.k3s = &coreosK3sModel{
				URL:    types.StringValue("https://mirror.example/k3s"),
				SHA256: types.StringNull(),
				Args:   types.ListNull(types.StringType),
			}
		})),
		"k3s.url and sha256 are set together",
	)
	assertErrorContains(
		t,
		runValidate(t, coreosData(ctx, t, true, func(p *coreosParts) {
			p.bs.Machine = types.StringNull()
		})),
		`machine is required when type = "coreos"`,
	)
	assertErrorContains(
		t,
		runValidate(t, coreosData(ctx, t, true, func(p *coreosParts) {
			p.c.Workloads = workloadsList(ctx, t, "tinkerbell", "app=(")
		})),
		"management.bootstrap.coreos.workloads[0].selector",
	)

	notSelfManaged := coreosData(ctx, t, true, nil)
	mgmt, _ := extractManagement(ctx, notSelfManaged)
	mgmt.SelfManaged = types.BoolValue(false)
	notSelfManaged.Management = mustObject(t, ctx, managementAttrTypes(), *mgmt)
	assertErrorContains(
		t,
		runValidate(t, notSelfManaged),
		`type = "coreos" requires management.self_managed = true`,
	)
}

func TestValidateManagementBootstrap_CoreOSManualBoot(t *testing.T) {
	ctx := context.Background()
	noBMC := []testMachine{
		{hostname: "nuc", ip: "10.0.0.50", mac: "aa:bb:cc:dd:ee:50", role: "worker"},
		kairosMachines[1],
	}
	manual := func(output types.String) *clusterResourceModel {
		data := coreosData(ctx, t, true, func(p *coreosParts) {
			p.bs.Boot = mustObject(t, ctx, bootAttrTypes(), bootModel{
				Method:   types.StringValue("manual"),
				Timeout:  types.StringNull(),
				Attempts: types.Int64Null(),
				Device:   types.StringNull(),
			})
			p.iso.Output = output
			p.serve = nil
		})
		data.Inventory = mustObject(t, ctx, inventoryAttrTypes(), inventoryModel{
			Manage:  types.BoolValue(true),
			Source:  types.StringNull(),
			Machine: buildTestMachineList(ctx, t, noBMC),
		})
		return data
	}
	assertErrorContains(
		t,
		runValidate(t, manual(types.StringNull())),
		`iso.output is required with boot.method = "manual"`,
	)
	data := manual(types.StringValue("/tmp/bootstrap.iso"))
	if diags := runValidate(t, data); diags.HasError() {
		t.Errorf("a manual boot needs no BMC, only the output: %v", diags)
	}
	unused := coreosData(ctx, t, true, func(p *coreosParts) {
		p.bs.Boot = mustObject(t, ctx, bootAttrTypes(), bootModel{
			Method:   types.StringValue("manual"),
			Timeout:  types.StringNull(),
			Attempts: types.Int64Null(),
			Device:   types.StringNull(),
		})
		p.iso.Output = types.StringValue("/tmp/bootstrap.iso")
		p.c.Upload = types.BoolValue(true)
	})
	if diags := validateConfig(t, ctx, unused); diags.HasError() {
		t.Errorf("a manual boot uses neither serve nor upload: %v", diags)
	}
	cfg, diags := buildCoreOSBootstrapConfig(ctx, data)
	if diags.HasError() || cfg.Boot.Method != bmc.BootMethodManual ||
		cfg.Machine.BMC.Address != "" {
		t.Errorf("manual config: %+v %v", cfg, diags)
	}
}

func TestBuildCreateOptions_CoreOSPivot(t *testing.T) {
	ctx := context.Background()
	data := coreosData(ctx, t, true, func(p *coreosParts) {
		p.c.Workloads = workloadsList(ctx, t,
			"tinkerbell", "app.kubernetes.io/instance=tinkerbell",
		)
	})
	opts, diags := buildCreateOptions(ctx, data)
	if diags.HasError() {
		t.Fatalf("diags: %v", diags)
	}
	if !opts.SelfManaged || opts.BootstrapMachine != "nuc" {
		t.Errorf("coreos pivots off the nuc: SelfManaged=%v BootstrapMachine=%q",
			opts.SelfManaged, opts.BootstrapMachine)
	}
	want := []capi.WorkloadSelector{
		{Namespace: "tinkerbell", Selector: "app.kubernetes.io/instance=tinkerbell"},
	}
	if !reflect.DeepEqual(opts.BootstrapWorkloads, want) {
		t.Errorf("BootstrapWorkloads = %+v, want %+v", opts.BootstrapWorkloads, want)
	}
}

func TestManagerFor_CoreOS(t *testing.T) {
	ctx := context.Background()
	mgr, diags := (&clusterResource{}).managerFor(ctx, coreosData(ctx, t, true, nil))
	if diags.HasError() || mgr == nil {
		t.Fatalf("manager = %v, diags = %v", mgr, diags)
	}
}

func TestProviderSecrets_BootstrapAndRoot(t *testing.T) {
	all := map[string]string{
		"coreos/server-ca.crt":    "ca",
		"coreos/etcd/peer-ca.key": "k",
		"bm-ca/tls.crt":           "root",
	}
	if got := bootstrapSecrets(all); len(got) != 2 || got["bm-ca/tls.crt"] != "" {
		t.Errorf("bootstrapSecrets = %v", got)
	}
	if got := rootSecrets(
		all,
	); !reflect.DeepEqual(
		got,
		map[string]string{"bm-ca/tls.crt": "root"},
	) {
		t.Errorf("rootSecrets = %v", got)
	}
	if rootSecrets(map[string]string{"coreos/x": "y"}) != nil || bootstrapSecrets(nil) != nil {
		t.Error("nothing left is nil")
	}
}

func TestKeptProviderSecrets(t *testing.T) {
	ctx := context.Background()
	pki := map[string]string{"coreos/server-ca.crt": "ca"}
	root := map[string]string{"bm-ca/tls.crt": "root"}
	state := &clusterResourceModel{}
	state.ProviderSecrets, _ = providerSecretsToDynamic(ctx, root)

	got := func(pe *capi.PhaseError, state *clusterResourceModel, planned types.Dynamic) map[string]string {
		t.Helper()
		v, d := keptProviderSecrets(ctx, pe, state, planned)
		if d.HasError() {
			t.Fatal(d)
		}
		m, _ := providerSecretsFromDynamic(ctx, v)
		return m
	}
	err := errors.New("boom")
	// A node started before the failure: its PKI is kept for the resume.
	if m := got(&capi.PhaseError{
		Bootstrap: &capi.Cluster{Name: "bm-bootstrap", ProviderSecrets: pki},
		Err:       err,
	}, nil, types.DynamicUnknown()); !reflect.DeepEqual(m, pki) {
		t.Errorf("bootstrap secrets = %v", m)
	}
	// What the run captured after the move wins.
	if m := got(&capi.PhaseError{
		Bootstrap: &capi.Cluster{ProviderSecrets: pki},
		Result:    &capi.ClusterResult{ProviderSecrets: root},
		Err:       err,
	}, nil, types.DynamicUnknown()); !reflect.DeepEqual(m, root) {
		t.Errorf("captured secrets = %v", m)
	}
	if m := got(
		&capi.PhaseError{Err: err},
		state,
		types.DynamicUnknown(),
	); !reflect.DeepEqual(
		m,
		root,
	) {
		t.Errorf("the state's = %v", m)
	}
	v, _ := keptProviderSecrets(ctx, &capi.PhaseError{Err: err}, nil, types.DynamicUnknown())
	if !v.IsNull() {
		t.Errorf("nothing to keep on a create: %v", v)
	}
}

func TestFinishedProviderSecrets(t *testing.T) {
	ctx := context.Background()
	pki := map[string]string{"coreos/server-ca.crt": "ca"}
	root := map[string]string{"bm-ca/tls.crt": "root"}
	withSecrets := func(m map[string]string) *clusterResourceModel {
		s := &clusterResourceModel{}
		s.ProviderSecrets, _ = providerSecretsToDynamic(ctx, m)
		return s
	}
	check := func(
		name string,
		result *capi.ClusterResult,
		state *clusterResourceModel,
		selfManaged bool,
		want map[string]string,
	) {
		t.Helper()
		v, hasRoot, d := finishedProviderSecrets(ctx, result, state, selfManaged)
		if d.HasError() {
			t.Fatal(d)
		}
		m, _ := providerSecretsFromDynamic(ctx, v)
		if len(want) == 0 && !v.IsNull() || len(want) > 0 && !reflect.DeepEqual(m, want) ||
			hasRoot != (len(want) > 0) {
			t.Errorf(
				"%s: secrets %v (null %v), hasRoot %v; want %v",
				name,
				m,
				v.IsNull(),
				hasRoot,
				want,
			)
		}
	}
	both := map[string]string{"coreos/server-ca.crt": "ca", "bm-ca/tls.crt": "root"}
	check("captured root, PKI dropped",
		&capi.ClusterResult{ProviderSecrets: both}, nil, true, root)
	check("a resume whose state kept the PKI and captured nothing",
		&capi.ClusterResult{}, withSecrets(pki), true, nil)
	check("a resume whose state holds PKI and root",
		&capi.ClusterResult{}, withSecrets(both), true, root)
	check("a cluster that already manages itself",
		&capi.ClusterResult{}, withSecrets(root), true, root)
	check("an external cluster is left as it is",
		&capi.ClusterResult{}, withSecrets(pki), false, pki)
	check("a fresh create that captured nothing",
		&capi.ClusterResult{}, nil, true, nil)
}

// The coreos block's own rules surface at plan time; cross-field rules that
// need the inventory wait for the apply.
func TestClusterResource_ValidateConfig_CoreOS(t *testing.T) {
	ctx := context.Background()
	if diags := validateConfig(t, ctx, coreosData(ctx, t, true, nil)); diags.HasError() {
		t.Fatalf("a well-formed coreos bootstrap: %v", diags)
	}
	noSum := coreosData(ctx, t, true, func(p *coreosParts) { p.iso.SHA256 = types.StringNull() })
	if diags := validateConfig(
		t,
		ctx,
		noSum,
	); !hasErrorContaining(
		diags,
		"iso.sha256 is required",
	) {
		t.Errorf("an http(s) ISO without sha256 fails the plan: %v", diags)
	}
	unknownISO := coreosData(ctx, t, true, func(p *coreosParts) { p.iso = nil })
	unknownISO.Management = func() types.Object {
		mgmt, _ := extractManagement(ctx, unknownISO)
		bs, _ := extractManagementBootstrap(ctx, mgmt)
		c, _ := extractCoreOS(ctx, bs)
		c.ISO = types.ObjectUnknown(coreosISOAttrTypes())
		bs.CoreOS = mustObject(t, ctx, coreosAttrTypes(), *c)
		mgmt.Bootstrap = mustObject(t, ctx, managementBootstrapAttrTypes(), *bs)
		return mustObject(t, ctx, managementAttrTypes(), *mgmt)
	}()
	if diags := validateConfig(t, ctx, unknownISO); diags.HasError() {
		t.Errorf("an iso known only at apply is not an error at plan: %v", diags)
	}

	both := coreosData(ctx, t, true, func(p *coreosParts) { p.c.Upload = types.BoolValue(true) })
	if diags := validateConfig(t, ctx, both); !hasErrorContaining(
		diags,
		"coreos.serve and upload = true are exclusive",
	) {
		t.Errorf("serve with upload fails the plan: %v", diags)
	}
	unknownUpload := coreosData(ctx, t, true, func(p *coreosParts) {
		p.c.Upload = types.BoolUnknown()
	})
	if diags := validateConfig(t, ctx, unknownUpload); diags.HasError() {
		t.Errorf("an upload known only at apply is not an error at plan: %v", diags)
	}
	unknownMethod := coreosData(ctx, t, true, func(p *coreosParts) {
		p.c.Upload = types.BoolValue(true)
		p.bs.Boot = mustObject(t, ctx, bootAttrTypes(), bootModel{
			Method:   types.StringUnknown(),
			Timeout:  types.StringNull(),
			Attempts: types.Int64Null(),
			Device:   types.StringNull(),
		})
	})
	if diags := validateConfig(t, ctx, unknownMethod); diags.HasError() {
		t.Errorf("a boot method known only at apply may be manual: %v", diags)
	}
}

// A resume whose state kept a CoreOS PKI plans provider_secrets unknown: the
// pivot replaces it with the root credential. A resume holding only the root
// credential keeps it planned as it is.
func TestClusterResource_ModifyPlan_ResumeWithAPKI(t *testing.T) {
	ctx := context.Background()
	withStatus := func(secrets map[string]string) *clusterResourceModel {
		m := coreosData(ctx, t, true, nil)
		m.Status = mustObject(t, ctx, statusAttrTypes(), statusModel{
			Phase:            types.StringValue(string(capi.PhaseInitialized)),
			Error:            types.StringValue("waiting for control plane: timeout"),
			Endpoint:         types.StringNull(),
			CACertificate:    types.StringNull(),
			Description:      types.StringNull(),
			BootstrapCluster: types.StringValue("test-bootstrap"),
			Conditions:       types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
		})
		m.ProviderSecrets, _ = providerSecretsToDynamic(ctx, secrets)
		return m
	}
	planned := func(state *clusterResourceModel) types.Dynamic {
		t.Helper()
		resp := modifyPlan(t, ctx, state, state)
		var got types.Dynamic
		resp.Diagnostics.Append(
			resp.Plan.GetAttribute(ctx, path.Root("provider_secrets"), &got)...)
		if resp.Diagnostics.HasError() {
			t.Fatal(resp.Diagnostics)
		}
		return got
	}
	pki := withStatus(map[string]string{"coreos/server-ca.crt": "ca"})
	if got := planned(pki); !got.IsUnknown() {
		t.Errorf("planned provider_secrets = %v, want unknown", got)
	}
	root := withStatus(map[string]string{"test-ca/tls.crt": "root"})
	if got := planned(root); !got.Equal(root.ProviderSecrets) {
		t.Errorf("planned provider_secrets = %v, want the state's", got)
	}
}
