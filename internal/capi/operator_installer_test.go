// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// talosProviders are the providers talos runs, as its Cluster API Operator
// objects name them.
func talosProviders() ProviderSet {
	set := ProviderSet{}
	set.Add(ProviderConfig{
		Name: "cluster-api", Type: ProviderTypeCore, Version: "v1.14.4",
		Manager: &ManagerConfig{FeatureGates: map[string]bool{
			"ClusterTopology": true, "MachineTaintPropagation": false,
		}},
	})
	set.Add(ProviderConfig{
		Name: "tinkerbell", Type: ProviderTypeInfrastructure, Version: "v0.12.0",
		FetchConfig: &FetchConfig{
			URL: "https://github.com/tinkerbell-community/cluster-api-provider-tinkerbell/releases/v0.12.0/infrastructure-components.yaml",
		},
		Manager: &ManagerConfig{FeatureGates: map[string]bool{"ClusterTopology": true}},
	})
	set.Add(ProviderConfig{
		Name: "unifi", Type: ProviderTypeIPAM, Version: "v0.5.2", Namespace: "unifi-ipam-system",
		FetchConfig: &FetchConfig{URL: "https://example.invalid/ipam-components.yaml"},
	})
	set.Add(ProviderConfig{Name: "helm", Type: ProviderTypeAddon, Version: "v0.6.4"})
	return set
}

func TestOperatorNamespace(t *testing.T) {
	for _, tc := range []struct {
		p    ProviderConfig
		want string
	}{
		{ProviderConfig{Name: "cluster-api", Type: ProviderTypeCore}, "capi-system"},
		{ProviderConfig{Name: "talos", Type: ProviderTypeBootstrap}, "talos-bootstrap-system"},
		{ProviderConfig{Name: "talos", Type: ProviderTypeControlPlane}, "talos-control-plane-system"},
		{ProviderConfig{Name: "tinkerbell", Type: ProviderTypeInfrastructure}, "tinkerbell-infrastructure-system"},
		{ProviderConfig{Name: "helm", Type: ProviderTypeAddon}, "helm-addon-system"},
		{ProviderConfig{Name: "unifi", Type: ProviderTypeIPAM}, "unifi-ipam-system"},
		{ProviderConfig{Name: "x", Type: ProviderTypeIPAM, Namespace: "custom"}, "custom"},
	} {
		if got := OperatorNamespace(tc.p); got != tc.want {
			t.Errorf("OperatorNamespace(%s/%s) = %q, want %q", tc.p.Type, tc.p.Name, got, tc.want)
		}
	}
}

func TestOperatorObjects_RendersOnlyWhatTheEntrySets(t *testing.T) {
	core := talosProviders()[ProviderTypeCore][0]
	objs, err := OperatorObjects(core, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2 || objs[0].GetKind() != "Namespace" || objs[0].GetName() != "capi-system" {
		t.Fatalf("objects = %v", kindsOf(objs))
	}
	cp := objs[1]
	if cp.GetAPIVersion() != "operator.cluster.x-k8s.io/v1alpha2" ||
		cp.GetKind() != "CoreProvider" ||
		cp.GetNamespace() != "capi-system" ||
		cp.GetName() != "cluster-api" {
		t.Fatalf("provider object = %s %s/%s", cp.GetKind(), cp.GetNamespace(), cp.GetName())
	}
	want := map[string]any{
		"version": "v1.14.4",
		"manager": map[string]any{"featureGates": map[string]any{
			"ClusterTopology": true, "MachineTaintPropagation": false,
		}},
	}
	if !reflect.DeepEqual(cp.Object["spec"], want) {
		t.Errorf("spec = %#v, want %#v", cp.Object["spec"], want)
	}

	// No fetch config: the operator's own registry finds the provider.
	helm := talosProviders()[ProviderTypeAddon][0]
	objs, err = OperatorObjects(helm, "")
	if err != nil {
		t.Fatal(err)
	}
	if spec := objs[len(objs)-1].Object["spec"]; !reflect.DeepEqual(
		spec,
		map[string]any{"version": "v0.6.4"},
	) {
		t.Errorf("helm spec = %#v", spec)
	}
}

func TestOperatorObjects_VariablesManifestsPatchesAndOwner(t *testing.T) {
	replicas := int64(2)
	p := ProviderConfig{
		Name: "tinkerbell", Type: ProviderTypeInfrastructure, Version: "v0.12.0",
		FetchConfig:           &FetchConfig{Owner: "tinkerbell-community"},
		ConfigVariables:       map[string]string{"TINKERBELL_IP": "10.1.40.40"},
		SecretConfigVariables: map[string]string{"TOKEN": "s3cret"},
		AdditionalManifests:   "apiVersion: v1\nkind: ConfigMap\n",
		ManifestPatches:       []string{`{"metadata":{"labels":{"a":"b"}}}`},
		Patches: []PatchConfig{{
			Patch:  `[{"op":"add","path":"/x","value":1}]`,
			Target: &PatchSelector{Kind: "Deployment", Name: "capt-controller-manager"},
		}},
		Deployment: &DeploymentConfig{
			Replicas: &replicas,
			Containers: []ContainerConfig{
				{
					Name:     "manager",
					ImageURL: "ghcr.io/x/capt:v0.12.0",
					Args:     map[string]string{"--v": "2"},
				},
			},
		},
	}
	objs, err := OperatorObjects(
		p,
		"https://github.com/tinkerbell/cluster-api-provider-tinkerbell/releases/latest/infrastructure-components.yaml",
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := kindsOf(
		objs,
	); !reflect.DeepEqual(
		got,
		[]string{"Namespace", "Secret", "ConfigMap", "InfrastructureProvider"},
	) {
		t.Fatalf("objects = %v", got)
	}
	secret, cm, provider := objs[1], objs[2], objs[3]
	data, _, _ := unstructured.NestedStringMap(secret.Object, "data")
	for k, v := range map[string]string{"TINKERBELL_IP": "10.1.40.40", "TOKEN": "s3cret"} {
		if data[k] != base64.StdEncoding.EncodeToString([]byte(v)) {
			t.Errorf("secret data[%s] = %q", k, data[k])
		}
	}
	if secret.GetNamespace() != "tinkerbell-infrastructure-system" ||
		secret.GetName() != "tinkerbell-infrastructure-variables" {
		t.Errorf("secret = %s/%s", secret.GetNamespace(), secret.GetName())
	}
	if m, _, _ := unstructured.NestedString(
		cm.Object,
		"data",
		"manifests",
	); m != p.AdditionalManifests {
		t.Errorf("configmap manifests = %q", m)
	}
	spec, ok := provider.Object["spec"].(map[string]any)
	if !ok {
		t.Fatalf("spec = %#v", provider.Object["spec"])
	}
	if got, _, _ := unstructured.NestedString(spec, "fetchConfig", "url"); got !=
		"https://github.com/tinkerbell-community/cluster-api-provider-tinkerbell/releases/v0.12.0/infrastructure-components.yaml" {
		t.Errorf("fetchConfig.url = %q", got)
	}
	if got, _, _ := unstructured.NestedString(
		spec,
		"configSecret",
		"name",
	); got != secret.GetName() {
		t.Errorf("configSecret.name = %q", got)
	}
	if got, _, _ := unstructured.NestedString(
		spec,
		"additionalManifests",
		"name",
	); got != cm.GetName() {
		t.Errorf("additionalManifests.name = %q", got)
	}
	if got, _, _ := unstructured.NestedSlice(spec, "manifestPatches"); len(got) != 1 {
		t.Errorf("manifestPatches = %v", got)
	}
	patches, _, _ := unstructured.NestedSlice(spec, "patches")
	if len(patches) != 1 {
		t.Fatalf("patches = %v", patches)
	}
	if patch, ok := patches[0].(map[string]any); !ok {
		t.Errorf("patches[0] = %#v", patches[0])
	} else if kind, _, _ := unstructured.NestedString(patch, "target", "kind"); kind != "Deployment" {
		t.Errorf("patches[0].target.kind = %q", kind)
	}
	if got, _, _ := unstructured.NestedInt64(spec, "deployment", "replicas"); got != 2 {
		t.Errorf("deployment.replicas = %d", got)
	}
	containers, _, _ := unstructured.NestedSlice(spec, "deployment", "containers")
	if len(containers) != 1 {
		t.Fatalf("deployment.containers = %v", containers)
	}
	if c, ok := containers[0].(map[string]any); !ok || c["imageUrl"] != "ghcr.io/x/capt:v0.12.0" {
		t.Errorf("deployment.containers[0] = %#v", containers[0])
	}
	// The spec must survive a JSON round trip, as the apply sends it.
	if _, err := json.Marshal(provider.Object); err != nil {
		t.Errorf("provider object does not encode: %v", err)
	}
}

func TestOperatorObjects_UnknownOwnerRepository(t *testing.T) {
	_, err := OperatorObjects(ProviderConfig{
		Name: "mine", Type: ProviderTypeIPAM, FetchConfig: &FetchConfig{Owner: "me"},
	}, "")
	if !errors.Is(err, ErrUnknownProviderRepository) {
		t.Fatalf("err = %v, want ErrUnknownProviderRepository", err)
	}
}

// operatorKinds are the kinds the fake operator cluster serves.
var operatorKinds = map[schema.GroupVersionKind]string{
	operatorGVK(ProviderTypeCore):           "coreproviders",
	operatorGVK(ProviderTypeBootstrap):      "bootstrapproviders",
	operatorGVK(ProviderTypeControlPlane):   "controlplaneproviders",
	operatorGVK(ProviderTypeInfrastructure): "infrastructureproviders",
	operatorGVK(ProviderTypeIPAM):           "ipamproviders",
	operatorGVK(ProviderTypeAddon):          "addonproviders",
	gvkSecret:                               "secrets",
	gvkConfigMap:                            "configmaps",
	gvkNamespace:                            "namespaces",
	gvkCRD:                                  "customresourcedefinitions",
}

// fakeOperatorCluster is a fake API server with the operator's kinds, server-side
// apply emulated as newFakeObjectClient does, and, with autoReady, an operator
// that reports every provider object installed at its spec.version.
type fakeOperatorCluster struct {
	client *ObjectClient
	fake   *dynamicfake.FakeDynamicClient
}

func newFakeOperatorCluster(
	t *testing.T,
	autoReady bool,
	objs ...runtime.Object,
) *fakeOperatorCluster {
	t.Helper()
	var versions []schema.GroupVersion
	seen := map[schema.GroupVersion]bool{}
	for gvk := range operatorKinds {
		if gv := gvk.GroupVersion(); !seen[gv] {
			seen[gv] = true
			versions = append(versions, gv)
		}
	}
	mapper := meta.NewDefaultRESTMapper(versions)
	listKinds := map[schema.GroupVersionResource]string{}
	for gvk, resource := range operatorKinds {
		gvr := gvk.GroupVersion().WithResource(resource)
		scope := meta.RESTScopeNamespace
		if gvk == gvkNamespace || gvk == gvkCRD {
			scope = meta.RESTScopeRoot
		}
		mapper.AddSpecific(
			gvk,
			gvr,
			gvk.GroupVersion().WithResource(strings.TrimSuffix(resource, "s")),
			scope,
		)
		listKinds[gvr] = gvk.Kind + "List"
	}
	fake := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		listKinds,
		objs...)
	fake.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa, ok := action.(k8stesting.PatchAction)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
			return false, nil, nil
		}
		var applied unstructured.Unstructured
		if err := json.Unmarshal(pa.GetPatch(), &applied.Object); err != nil {
			return true, nil, err
		}
		existing, err := fake.Tracker().Get(pa.GetResource(), pa.GetNamespace(), pa.GetName())
		if apierrors.IsNotFound(err) {
			applied.SetGeneration(1)
			return true, &applied, fake.Tracker().
				Create(pa.GetResource(), &applied, pa.GetNamespace())
		}
		if err != nil {
			return true, nil, err
		}
		live, ok := existing.(*unstructured.Unstructured)
		if !ok {
			return true, nil, errors.New("unexpected tracker object")
		}
		merged := live.DeepCopy()
		if !reflect.DeepEqual(merged.Object["spec"], applied.Object["spec"]) {
			merged.SetGeneration(merged.GetGeneration() + 1)
		}
		for _, k := range []string{"spec", "data"} {
			if v, ok := applied.Object[k]; ok {
				merged.Object[k] = v
			}
		}
		return true, merged, fake.Tracker().Update(pa.GetResource(), merged, pa.GetNamespace())
	})
	if autoReady {
		fake.PrependReactor(
			"get",
			"*",
			func(action k8stesting.Action) (bool, runtime.Object, error) {
				ga, ok := action.(k8stesting.GetAction)
				if !ok {
					return false, nil, nil
				}
				if !strings.HasSuffix(ga.GetResource().Resource, "providers") {
					return false, nil, nil
				}
				obj, err := fake.Tracker().Get(ga.GetResource(), ga.GetNamespace(), ga.GetName())
				if err != nil {
					return true, nil, err
				}
				live, ok := obj.(*unstructured.Unstructured)
				if !ok {
					return true, nil, errors.New("unexpected tracker object")
				}
				u := live.DeepCopy()
				version, _, _ := unstructured.NestedString(u.Object, "spec", "version")
				u.Object["status"] = map[string]any{
					"observedGeneration": u.GetGeneration(),
					"installedVersion":   version,
					"conditions":         []any{map[string]any{"type": "Ready", "status": "True"}},
				}
				return true, u, nil
			},
		)
	}
	cluster := &Cluster{Name: "talos", KubeconfigPath: "/nonexistent"}
	return &fakeOperatorCluster{
		client: NewObjectClientFor(cluster, fake, mapper, nil, DefaultFieldManager),
		fake:   fake,
	}
}

func (f *fakeOperatorCluster) installer() *OperatorInstaller {
	return &OperatorInstaller{
		open:       func(*Cluster) (*ObjectClient, error) { return f.client, nil },
		defaultURL: func(context.Context, ProviderConfig) string { return "" },
		timeout:    200 * time.Millisecond,
		poll:       10 * time.Millisecond,
	}
}

func operatorCRDObject() *unstructured.Unstructured {
	crd := &unstructured.Unstructured{Object: map[string]any{}}
	crd.SetGroupVersionKind(gvkCRD)
	crd.SetName(operatorCRD)
	return crd
}

func providerObject(
	t ProviderType,
	ns, name string,
	spec map[string]any,
) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	obj.SetGroupVersionKind(operatorGVK(t))
	obj.SetNamespace(ns)
	obj.SetName(name)
	obj.SetGeneration(1)
	return obj
}

func kindsOf(objs []unstructured.Unstructured) []string {
	out := make([]string, 0, len(objs))
	for _, o := range objs {
		out = append(out, o.GetKind())
	}
	return out
}

func TestOperatorInstaller_InitAppliesEveryProviderAndWaits(t *testing.T) {
	f := newFakeOperatorCluster(t, true, operatorCRDObject())
	cluster := &Cluster{Name: "talos"}
	if err := f.installer().
		Init(context.Background(), cluster, InitOptions{Providers: talosProviders()}); err != nil {
		t.Fatal(err)
	}
	for _, p := range talosProviders().All() {
		live, err := f.client.Get(
			context.Background(),
			operatorGVK(p.Type),
			OperatorNamespace(p),
			p.Name,
		)
		if err != nil {
			t.Fatalf("%s %s: %v", p.Type, p.Name, err)
		}
		if v, _, _ := unstructured.NestedString(live.Object, "spec", "version"); v != p.Version {
			t.Errorf("%s %s version = %q, want %q", p.Type, p.Name, v, p.Version)
		}
	}
	// Applied in install order, core first, each under the provider's manager.
	var order []string
	for _, a := range f.fake.Actions() {
		pa, ok := a.(k8stesting.PatchAction)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType ||
			!strings.HasSuffix(pa.GetResource().Resource, "providers") {
			continue
		}
		order = append(order, pa.GetResource().Resource)
	}
	want := []string{"coreproviders", "infrastructureproviders", "ipamproviders", "addonproviders"}
	if !reflect.DeepEqual(order, want) {
		t.Errorf("apply order = %v, want %v", order, want)
	}
}

func TestOperatorInstaller_InitAdoptsAnInstalledProviderWithoutChangingIt(t *testing.T) {
	live := providerObject(ProviderTypeCore, "capi-system", "cluster-api", map[string]any{
		"version": "v1.14.4",
		"manager": map[string]any{"featureGates": map[string]any{
			"ClusterTopology": true, "MachineTaintPropagation": false,
		}},
	})
	f := newFakeOperatorCluster(t, true, operatorCRDObject(), live)
	set := ProviderSet{}
	set.Add(talosProviders()[ProviderTypeCore][0])
	if err := f.installer().
		Init(context.Background(), &Cluster{Name: "talos"}, InitOptions{Providers: set}); err != nil {
		t.Fatal(err)
	}
	got, err := f.client.Get(
		context.Background(),
		operatorGVK(ProviderTypeCore),
		"capi-system",
		"cluster-api",
	)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetGeneration() != 1 {
		t.Errorf(
			"adopting an identical provider changed its spec (generation %d)",
			got.GetGeneration(),
		)
	}
}

// The operator writes observedGeneration only after an install or upgrade,
// so a provider whose spec changed without one (the core provider the
// operator chart created, then taken over by Terraform) reports an older
// generation for good. An apply that leaves the spec as it is must not wait
// for it; one that changes the spec still does.
func TestOperatorInstaller_StaleObservedGenerationOnlyBlocksAChange(t *testing.T) {
	stale := func(version string) *unstructured.Unstructured {
		live := providerObject(ProviderTypeCore, "capi-system", "cluster-api", map[string]any{
			"version": version,
			"manager": map[string]any{"featureGates": map[string]any{
				"ClusterTopology": true, "MachineTaintPropagation": false,
			}},
		})
		live.SetGeneration(3)
		live.Object["status"] = map[string]any{
			"observedGeneration": int64(1),
			"installedVersion":   version,
			"conditions":         []any{map[string]any{"type": "Ready", "status": "True"}},
		}
		return live
	}
	set := ProviderSet{}
	set.Add(talosProviders()[ProviderTypeCore][0])

	f := newFakeOperatorCluster(t, false, operatorCRDObject(), stale("v1.14.4"))
	if err := f.installer().
		Init(context.Background(), &Cluster{Name: "talos"}, InitOptions{Providers: set}); err != nil {
		t.Fatalf("an unchanged provider waited on its observedGeneration: %v", err)
	}

	f = newFakeOperatorCluster(t, false, operatorCRDObject(), stale("v1.14.3"))
	err := f.installer().
		Init(context.Background(), &Cluster{Name: "talos"}, InitOptions{Providers: set})
	if !errors.Is(err, ErrWaitTimeout) || !strings.Contains(err.Error(), "not yet observed") {
		t.Fatalf("err = %v, want a timeout waiting for the new generation", err)
	}
}

func TestOperatorInstaller_InitKeepsTheVersionOfAnUnpinnedEntry(t *testing.T) {
	live := providerObject(
		ProviderTypeAddon,
		"helm-addon-system",
		"helm",
		map[string]any{"version": "v0.6.4"},
	)
	core := providerObject(
		ProviderTypeCore,
		"capi-system",
		"cluster-api",
		map[string]any{"version": "v1.14.4"},
	)
	f := newFakeOperatorCluster(t, true, operatorCRDObject(), live, core)
	set := ProviderSet{}
	set.Add(ProviderConfig{Name: "helm", Type: ProviderTypeAddon})
	if err := f.installer().
		Init(context.Background(), &Cluster{Name: "talos"}, InitOptions{Providers: set}); err != nil {
		t.Fatal(err)
	}
	got, _ := f.client.Get(
		context.Background(),
		operatorGVK(ProviderTypeAddon),
		"helm-addon-system",
		"helm",
	)
	if v, _, _ := unstructured.NestedString(got.Object, "spec", "version"); v != "v0.6.4" {
		t.Errorf("unpinned entry's version = %q, want the installed v0.6.4", v)
	}
}

func TestOperatorInstaller_RequiresTheOperator(t *testing.T) {
	f := newFakeOperatorCluster(t, true)
	err := f.installer().
		Init(context.Background(), &Cluster{Name: "talos"}, InitOptions{Providers: talosProviders()})
	if !errors.Is(err, ErrOperatorNotInstalled) {
		t.Fatalf("err = %v, want ErrOperatorNotInstalled", err)
	}
	if !errors.Is(err, ErrCAPIInit) {
		t.Errorf("err = %v, want it wrapped as an init failure", err)
	}
}

func TestOperatorInstaller_RequiresACoreProvider(t *testing.T) {
	f := newFakeOperatorCluster(t, true, operatorCRDObject())
	set := ProviderSet{}
	set.Add(ProviderConfig{Name: "helm", Type: ProviderTypeAddon, Version: "v0.6.4"})
	err := f.installer().
		Init(context.Background(), &Cluster{Name: "talos"}, InitOptions{Providers: set})
	if err == nil || !strings.Contains(err.Error(), "no core provider") {
		t.Fatalf("err = %v, want a missing core provider", err)
	}
}

func TestOperatorInstaller_WaitNamesWhatTheOperatorReports(t *testing.T) {
	f := newFakeOperatorCluster(t, false, operatorCRDObject())
	set := ProviderSet{}
	set.Add(talosProviders()[ProviderTypeCore][0])
	err := f.installer().
		Init(context.Background(), &Cluster{Name: "talos"}, InitOptions{Providers: set})
	if !errors.Is(err, ErrWaitTimeout) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if !strings.Contains(err.Error(), "CoreProvider capi-system/cluster-api") ||
		!strings.Contains(err.Error(), `want "v1.14.4"`) {
		t.Errorf("err = %v, want it to name the provider and the version it waits for", err)
	}
}

func TestOperatorInstaller_UpgradeAppliesOnlyTheTargets(t *testing.T) {
	core := providerObject(
		ProviderTypeCore,
		"capi-system",
		"cluster-api",
		map[string]any{"version": "v1.14.3"},
	)
	helm := providerObject(
		ProviderTypeAddon,
		"helm-addon-system",
		"helm",
		map[string]any{"version": "v0.6.3"},
	)
	f := newFakeOperatorCluster(t, true, operatorCRDObject(), core, helm)
	err := f.installer().Upgrade(context.Background(), &Cluster{Name: "talos"}, UpgradeOptions{
		Providers: talosProviders(),
		Targets:   []ProviderKey{{Type: ProviderTypeCore, Name: "cluster-api"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotCore, _ := f.client.Get(
		context.Background(),
		operatorGVK(ProviderTypeCore),
		"capi-system",
		"cluster-api",
	)
	if v, _, _ := unstructured.NestedString(gotCore.Object, "spec", "version"); v != "v1.14.4" {
		t.Errorf("core version = %q, want v1.14.4", v)
	}
	gotHelm, _ := f.client.Get(
		context.Background(),
		operatorGVK(ProviderTypeAddon),
		"helm-addon-system",
		"helm",
	)
	if v, _, _ := unstructured.NestedString(gotHelm.Object, "spec", "version"); v != "v0.6.3" {
		t.Errorf("helm version = %q, want it left at v0.6.3", v)
	}
}

func TestOperatorInstaller_UninstallDeletesByNameInAnyNamespace(t *testing.T) {
	core := providerObject(ProviderTypeCore, "capi-system", "cluster-api", map[string]any{})
	ipam := providerObject(ProviderTypeIPAM, "somewhere-else", "unifi", map[string]any{})
	f := newFakeOperatorCluster(t, true, operatorCRDObject(), core, ipam)
	set := ProviderSet{}
	set.Add(ProviderConfig{Name: "unifi", Type: ProviderTypeIPAM})
	if err := f.installer().
		Uninstall(context.Background(), &Cluster{Name: "talos"}, UninstallOptions{Providers: set}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Get(
		context.Background(),
		operatorGVK(ProviderTypeIPAM),
		"somewhere-else",
		"unifi",
	); !errors.Is(
		err,
		ErrObjectNotFound,
	) {
		t.Errorf("unifi still exists: %v", err)
	}
	if _, err := f.client.Get(
		context.Background(),
		operatorGVK(ProviderTypeCore),
		"capi-system",
		"cluster-api",
	); err != nil {
		t.Errorf("core was removed too: %v", err)
	}
}

func TestOperatorInstaller_Installed(t *testing.T) {
	core := providerObject(
		ProviderTypeCore,
		"capi-system",
		"cluster-api",
		map[string]any{"version": "v1.14.4"},
	)
	f := newFakeOperatorCluster(t, true, operatorCRDObject(), core)
	got, err := f.installer().Installed(context.Background(), &Cluster{Name: "talos"})
	if err != nil {
		t.Fatal(err)
	}
	want := []InstalledProvider{
		{Name: "cluster-api", Type: ProviderTypeCore, Version: "v1.14.4", Namespace: "capi-system"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Installed = %+v, want %+v", got, want)
	}
}

func TestManager_ReconcileProviders_UsesTheConfiguredInstaller(t *testing.T) {
	clusterctl, operator := &MockInstaller{}, &MockInstaller{}
	mgr := NewManager(
		WithInstaller(clusterctl),
		WithOperatorInstaller(operator),
		WithManifestGenerator(&MockManifestGenerator{}),
		WithApplier(&MockApplier{}),
		WithWaiter(&MockWaiter{}),
		WithInfoRetriever(&MockKubeconfigRetriever{}),
		WithDescriber(&MockClusterDescriber{}),
	)
	removed := ProviderSet{}
	removed.Add(ProviderConfig{Name: "helm", Type: ProviderTypeAddon})
	opts := CreateClusterOptions{
		Name: "test", ManagementKubeconfig: "/tmp/mgmt", Providers: dockerProviders(),
		UpgradeProviders:  []ProviderKey{{Type: ProviderTypeInfrastructure, Name: "docker"}},
		RemovedProviders:  removed,
		ProviderInstaller: InstallerOperator,
	}
	if _, err := mgr.CreateCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if n := len(
		clusterctl.InitCalls,
	) + len(
		clusterctl.UpgradeCalls,
	) + len(
		clusterctl.UninstallCalls,
	); n != 0 {
		t.Errorf("clusterctl ran %d times in operator mode", n)
	}
	if len(operator.InitCalls) != 1 || len(operator.UpgradeCalls) != 1 ||
		len(operator.UninstallCalls) != 1 {
		t.Errorf("operator init/upgrade/uninstall = %d/%d/%d, want 1/1/1",
			len(operator.InitCalls), len(operator.UpgradeCalls), len(operator.UninstallCalls))
	}
}
