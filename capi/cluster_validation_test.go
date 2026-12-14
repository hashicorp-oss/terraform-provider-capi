// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// withNulls is v with every attribute typ declares and v leaves out set to
// null, so a configuration written as a partial JSON object decodes.
func withNulls(typ tftypes.Type, v any) any {
	switch t := typ.(type) {
	case tftypes.Object:
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		for name, attrType := range t.AttributeTypes {
			m[name] = withNulls(attrType, m[name])
		}
		return m
	case tftypes.Map:
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		for k, e := range m {
			m[k] = withNulls(t.ElementType, e)
		}
		return m
	case tftypes.List:
		l, ok := v.([]any)
		if !ok {
			return v
		}
		for i, e := range l {
			l[i] = withNulls(t.ElementType, e)
		}
		return l
	}
	return v
}

// at returns the object at keys in m, creating the objects on the way.
func at(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		next, ok := m[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[k] = next
		}
		m = next
	}
	return m
}

// talosPivot is the talos example's configuration as a pivot: the planned
// talos cluster (testdata/v7/talos-plan.json) with a CoreOS bootstrap node
// and a CNI, valid as it stands.
func talosPivot(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile("testdata/v7/talos-plan.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for _, computed := range []string{
		"id", "endpoint", "ca_certificate", "phase", "ref", "provider_secrets",
	} {
		m[computed] = nil
	}
	m["cni"] = map[string]any{"cilium": map[string]any{"version": "1.18.4"}}
	m["bootstrap"] = map[string]any{"coreos": map[string]any{
		"machine": map[string]any{
			"name": "talos-boot",
			"mac":  "02:00:00:00:00:b1",
			"ip":   "10.1.40.30",
			"bmc": map[string]any{
				"host":        "10.0.147.7",
				"protocol":    "redfish",
				"username":    "admin",
				"password_wo": "secret",
			},
		},
		"iso": map[string]any{
			"url":    "https://example.com/fedora-coreos-live.iso",
			"sha256": strings.Repeat("a", 64),
		},
		"address": "10.1.40.30",
		"serve":   map[string]any{"listen": ":8080", "url": "http://10.1.40.5:8080"},
	}}
	return m
}

// validateV7 runs ValidateConfig on the configuration m.
func validateV7(t *testing.T, m map[string]any) diag.Diagnostics {
	t.Helper()
	ctx := context.Background()
	s := schemaOf(t, NewClusterResource())
	typ := s.Type().TerraformType(ctx)
	data, err := json.Marshal(withNulls(typ, m))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := tftypes.ValueFromJSONWithOpts(data, typ, tftypes.ValueFromJSONOpts{})
	if err != nil {
		t.Fatal(err)
	}
	resp := &resource.ValidateConfigResponse{}
	(&clusterResource{}).ValidateConfig(
		ctx,
		resource.ValidateConfigRequest{Config: tfsdk.Config{Schema: s, Raw: raw}},
		resp,
	)
	return resp.Diagnostics
}

// assertErrorAt fails unless diags holds an error at p whose text has want.
func assertErrorAt(t *testing.T, diags diag.Diagnostics, p path.Path, want string) {
	t.Helper()
	for _, d := range diags.Errors() {
		withPath, ok := d.(diag.DiagnosticWithPath)
		if ok && withPath.Path().Equal(p) &&
			strings.Contains(d.Summary()+" "+d.Detail(), want) {
			return
		}
	}
	t.Errorf("no error at %s mentioning %q in %v", p, want, diags)
}

func TestClusterValidate_TalosPivotIsValid(t *testing.T) {
	if diags := validateV7(t, talosPivot(t)); diags.HasError() {
		t.Fatalf("the talos pivot is refused: %v", diags)
	}
}

func TestClusterValidate_ExactlyOneStack(t *testing.T) {
	both := talosPivot(t)
	at(both, "stack")["docker_kubeadm"] = map[string]any{}
	assertErrorAt(t, validateV7(t, both), path.Root("stack"), "exactly one")

	neither := talosPivot(t)
	at(neither, "stack")["tinkerbell_talos"] = nil
	assertErrorAt(t, validateV7(t, neither), path.Root("stack"), "exactly one")
}

// Ruling 1: an imported cluster may leave its CNI to others, a pivot
// cannot.
func TestClusterValidate_CNIRequiredWithBootstrap(t *testing.T) {
	m := talosPivot(t)
	m["cni"] = nil
	assertErrorAt(t, validateV7(t, m), path.Root("cni"), "bootstrap")

	imported := talosPivot(t)
	imported["cni"], imported["bootstrap"] = nil, nil
	if diags := validateV7(t, imported); diags.HasError() {
		t.Errorf("a cluster without bootstrap needs no cni: %v", diags)
	}
}

func TestClusterValidate_AddressRange(t *testing.T) {
	m := talosPivot(t)
	at(m, "addresses")["pool"] = nil
	at(m, "addresses")["range"] = map[string]any{"start": "10.1.40.21", "end": "10.1.40.29"}
	if diags := validateV7(t, m); diags.HasError() {
		t.Fatalf("machines inside the range are refused: %v", diags)
	}

	outside := talosPivot(t)
	at(outside, "addresses")["pool"] = nil
	at(outside, "addresses")["range"] = map[string]any{"start": "10.1.40.21", "end": "10.1.40.29"}
	at(outside, "control_plane", "machines", "talos-cp-a")["ip"] = "10.1.40.40"
	assertErrorAt(t, validateV7(t, outside),
		path.Root("control_plane").AtName("machines").AtMapKey("talos-cp-a").AtName("ip"),
		"10.1.40.21-10.1.40.29")

	endpoint := talosPivot(t)
	at(endpoint, "addresses")["pool"] = nil
	at(endpoint, "addresses")["range"] = map[string]any{"start": "10.1.40.21", "end": "10.1.40.29"}
	at(endpoint, "network", "endpoint")["host"] = "10.1.40.25"
	assertErrorAt(t, validateV7(t, endpoint),
		path.Root("network").AtName("endpoint").AtName("host"), "10.1.40.21-10.1.40.29")
}

func TestClusterValidate_BootstrapBMCCredentials(t *testing.T) {
	bmc := path.Root("bootstrap").AtName("coreos").AtName("machine").AtName("bmc")
	noPassword := talosPivot(t)
	at(noPassword, "bootstrap", "coreos", "machine", "bmc")["password_wo"] = nil
	assertErrorAt(t, validateV7(t, noPassword), bmc, "password_wo")

	noBMC := talosPivot(t)
	at(noBMC, "bootstrap", "coreos", "machine")["bmc"] = nil
	assertErrorAt(t, validateV7(t, noBMC), bmc, "manual")

	manual := talosPivot(t)
	at(manual, "bootstrap", "coreos", "machine")["bmc"] = nil
	at(manual, "bootstrap", "coreos")["boot"] = map[string]any{"method": "manual"}
	at(manual, "bootstrap", "coreos")["serve"] = nil
	at(manual, "bootstrap", "coreos", "iso")["output"] = "/tmp/live.iso"
	if diags := validateV7(t, manual); diags.HasError() {
		t.Errorf("a manual boot needs no BMC: %v", diags)
	}
}

func TestClusterValidate_BootstrapAddressIsNotTinkerbells(t *testing.T) {
	m := talosPivot(t)
	at(m, "bootstrap", "coreos")["address"] = "10.1.40.10"
	assertErrorAt(t, validateV7(t, m),
		path.Root("bootstrap").AtName("coreos").AtName("address"),
		"stack.tinkerbell_talos.tinkerbell.address")
}

// Ruling 5: the seed is the first control plane by sorted name.
func TestClusterValidate_BootstrapMachineIsNotTheSeed(t *testing.T) {
	m := talosPivot(t)
	at(m, "bootstrap", "coreos", "machine")["name"] = "talos-cp-a"
	assertErrorAt(t, validateV7(t, m),
		path.Root("bootstrap").AtName("coreos").AtName("machine").AtName("name"), "seed")
}

func TestClusterValidate_ManagementAndBootstrapExclusive(t *testing.T) {
	m := talosPivot(t)
	m["management"] = map[string]any{"cluster": map[string]any{"name": "mgmt"}}
	assertErrorAt(t, validateV7(t, m), path.Root("bootstrap"), "management")
}

// The install Task names the actions' images; there is no default
// repository (Task 4).
func TestClusterValidate_TinkerbellActionsRequired(t *testing.T) {
	m := talosPivot(t)
	at(m, "stack", "tinkerbell_talos", "tinkerbell")["actions"] = nil
	assertErrorAt(t, validateV7(t, m),
		path.Root("stack").AtName("tinkerbell_talos").AtName("tinkerbell").AtName("actions"),
		"repository")
}

// The CoreOS block's own rules run at plan time, under schema 7's paths.
func TestClusterValidate_CoreOSBlock(t *testing.T) {
	m := talosPivot(t)
	at(m, "bootstrap", "coreos", "iso")["sha256"] = nil
	diags := validateV7(t, m)
	assertErrorAt(t, diags, path.Root("bootstrap").AtName("coreos"), "bootstrap.coreos.iso.sha256")
	for _, d := range diags.Errors() {
		if strings.Contains(d.Detail(), "management.bootstrap") {
			t.Errorf("a schema-6 path in %q", d.Detail())
		}
	}

	both := talosPivot(t)
	at(both, "bootstrap", "coreos")["upload"] = true
	assertErrorAt(t, validateV7(t, both), path.Root("bootstrap").AtName("coreos"), "exclusive")
}

// A pivot whose control plane names no machines yet has no seed to
// compare with.
func TestClusterValidate_NoMachinesNoSeed(t *testing.T) {
	m := talosPivot(t)
	at(m, "control_plane")["machines"] = map[string]any{}
	for _, d := range validateV7(t, m).Errors() {
		if strings.Contains(d.Detail(), "seed") {
			t.Errorf("an empty machines map has a seed: %s", d.Detail())
		}
	}
}

// dockerManaged is a docker_kubeadm cluster managed by the cluster the
// reference names in managerNamespace.
func dockerManaged(namespace, managerNamespace string) map[string]any {
	m := map[string]any{
		"name":               "dev",
		"namespace":          namespace,
		"kubernetes_version": "v1.31.0",
		"stack":              map[string]any{"docker_kubeadm": map[string]any{}},
		"control_plane":      map[string]any{"replicas": 1},
	}
	if managerNamespace != "" {
		m["management"] = map[string]any{"cluster": map[string]any{
			"name":           "mgmt",
			"namespace":      managerNamespace,
			"endpoint":       "https://mgmt.test:6443",
			"ca_certificate": "ca",
			"token":          "t",
		}}
	}
	return m
}

// The docker stack renders no CNI and a CAPD cluster cannot run its own
// controllers: it is always managed by another cluster.
func TestClusterValidate_DockerKubeadmNeedsManagement(t *testing.T) {
	assertErrorAt(t, validateV7(t, dockerManaged("default", "")),
		path.Root("management"), "docker_kubeadm")
	if diags := validateV7(t, dockerManaged("default", "default")); diags.HasError() {
		t.Errorf("a managed docker cluster is refused: %v", diags)
	}
}

// A managed cluster's objects are written with its manager's token, whose
// Role is in the manager's namespace: another namespace would be refused
// at apply with a 403.
func TestClusterValidate_ManagedInTheManagersNamespace(t *testing.T) {
	assertErrorAt(t, validateV7(t, dockerManaged("dev", "mgmt")),
		path.Root("namespace"), "mgmt")
	if diags := validateV7(t, dockerManaged("mgmt", "mgmt")); diags.HasError() {
		t.Errorf("a cluster in its manager's namespace is refused: %v", diags)
	}
	// An unset namespace is "default".
	m := dockerManaged("", "default")
	delete(m, "namespace")
	if diags := validateV7(t, m); diags.HasError() {
		t.Errorf("the default namespace is refused: %v", diags)
	}
}
