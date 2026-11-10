// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterctlv1 "sigs.k8s.io/cluster-api/cmd/clusterctl/api/v1alpha3"
	clusterctlclient "sigs.k8s.io/cluster-api/cmd/clusterctl/client"
	"sigs.k8s.io/cluster-api/cmd/clusterctl/client/config"
)

func makeDeployment(name string) unstructured.Unstructured {
	return unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata": map[string]any{
				"name":      name,
				"namespace": "test-system",
			},
			"spec": map[string]any{
				"replicas": int64(1),
				"template": map[string]any{
					"spec": map[string]any{
						"serviceAccountName": "default",
						"containers": []any{
							map[string]any{
								"name":  "manager",
								"image": "example.com/controller:v1",
								"args":  []any{"--leader-elect=true", "--v=1"},
							},
						},
					},
				},
			},
		},
	}
}

func makeConfigMap(name string) unstructured.Unstructured {
	return unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]any{
				"name":      name,
				"namespace": "test-system",
			},
			"data": map[string]any{
				"key": "value",
			},
		},
	}
}

func TestCustomizeDeployment_Replicas(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}
	replicas := int64(3)
	cfg := &DeploymentConfig{Replicas: &replicas}

	result, err := customizeDeployment(objs, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got, _, _ := unstructured.NestedInt64(result[0].Object, "spec", "replicas")
	if got != 3 {
		t.Errorf("expected replicas 3, got %d", got)
	}
}

func TestCustomizeDeployment_NodeSelector(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}
	cfg := &DeploymentConfig{
		NodeSelector: map[string]string{"node-role": "infra"},
	}

	result, err := customizeDeployment(objs, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	ns, _, _ := unstructured.NestedStringMap(
		result[0].Object,
		"spec",
		"template",
		"spec",
		"nodeSelector",
	)
	if ns["node-role"] != "infra" {
		t.Errorf("expected nodeSelector 'node-role: infra', got %v", ns)
	}
}

func TestCustomizeDeployment_ServiceAccountName(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}
	cfg := &DeploymentConfig{ServiceAccountName: "custom-sa"}

	result, err := customizeDeployment(objs, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	sa, _, _ := unstructured.NestedString(
		result[0].Object,
		"spec",
		"template",
		"spec",
		"serviceAccountName",
	)
	if sa != "custom-sa" {
		t.Errorf("expected serviceAccountName 'custom-sa', got %q", sa)
	}
}

func TestCustomizeDeployment_ContainerImage(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}
	cfg := &DeploymentConfig{
		Containers: []ContainerConfig{
			{Name: "manager", ImageURL: "example.com/controller:v2"},
		},
	}

	result, err := customizeDeployment(objs, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	containers, _, _ := unstructured.NestedSlice(
		result[0].Object,
		"spec",
		"template",
		"spec",
		"containers",
	)
	cMap := containers[0].(map[string]any)
	if cMap["image"] != "example.com/controller:v2" {
		t.Errorf("expected image 'example.com/controller:v2', got %v", cMap["image"])
	}
}

func TestCustomizeDeployment_SkipsNonControllerManager(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("webhook-server")}
	replicas := int64(5)
	cfg := &DeploymentConfig{Replicas: &replicas}

	result, err := customizeDeployment(objs, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got, _, _ := unstructured.NestedInt64(result[0].Object, "spec", "replicas")
	if got != 1 {
		t.Errorf("expected replicas unchanged at 1, got %d", got)
	}
}

func TestCustomizeManager_FeatureGates(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}
	cfg := &ManagerConfig{
		FeatureGates: map[string]bool{"MachinePool": true, "ClusterTopology": false},
	}

	result, err := customizeManager(objs, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	containers, _, _ := unstructured.NestedSlice(
		result[0].Object,
		"spec",
		"template",
		"spec",
		"containers",
	)
	cMap := containers[0].(map[string]any)
	args := cMap["args"].([]any)

	// Gates in key order, whatever order the map iterates in.
	want := "--feature-gates=ClusterTopology=false,MachinePool=true"
	found := false
	for _, a := range args {
		if a == want {
			found = true
		}
	}
	if !found {
		t.Errorf("expected %s, got args: %v", want, args)
	}
}

// Map-valued arguments render in key order on every run, so the Deployment
// a clusterctl upgrade re-renders is byte-identical and nothing rolls.
func TestCustomizeArgs_Deterministic(t *testing.T) {
	render := func() ([]any, []any) {
		objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}
		objs, err := customizeManager(objs, &ManagerConfig{
			FeatureGates: map[string]bool{"Zeta": true, "Alpha": false, "Mid": true},
			AdditionalArgs: map[string]string{
				"--zz-last": "1", "--aa-first": "2", "metrics-bind-addr": ":8080",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		objs, err = customizeDeployment(objs, &DeploymentConfig{
			Containers: []ContainerConfig{{
				Name: "manager",
				Args: map[string]string{"--sync-period": "5m", "--leader-elect": "false"},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		containers, _, _ := unstructured.NestedSlice(
			objs[0].Object, "spec", "template", "spec", "containers",
		)
		manager, ok := containers[0].(map[string]any)
		if !ok {
			t.Fatalf("container = %T", containers[0])
		}
		args, ok := manager["args"].([]any)
		if !ok {
			t.Fatalf("args = %T", manager["args"])
		}
		return args, args
	}
	want := []any{
		"--leader-elect=false",
		"--v=1",
		"--feature-gates=Alpha=false,Mid=true,Zeta=true",
		"--aa-first=2",
		"--zz-last=1",
		"--metrics-bind-addr=:8080",
		"--sync-period=5m",
	}
	for i := 0; i < 20; i++ {
		got, _ := render()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("render %d: args = %v, want %v", i, got, want)
		}
	}
}

func TestCustomizeManager_Verbosity(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}
	v := int64(5)
	cfg := &ManagerConfig{Verbosity: &v}

	result, err := customizeManager(objs, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	containers, _, _ := unstructured.NestedSlice(
		result[0].Object,
		"spec",
		"template",
		"spec",
		"containers",
	)
	cMap := containers[0].(map[string]any)
	args := cMap["args"].([]any)

	found := false
	for _, a := range args {
		if a.(string) == "--v=5" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected --v=5, got args: %v", args)
	}
}

func TestCustomizeManager_ReplacesExistingArg(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}
	v := int64(3)
	cfg := &ManagerConfig{Verbosity: &v}

	result, err := customizeManager(objs, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	containers, _, _ := unstructured.NestedSlice(
		result[0].Object,
		"spec",
		"template",
		"spec",
		"containers",
	)
	cMap := containers[0].(map[string]any)
	args := cMap["args"].([]any)

	vCount := 0
	for _, a := range args {
		s := a.(string)
		if len(s) >= 4 && s[:4] == "--v=" {
			vCount++
		}
	}
	if vCount != 1 {
		t.Errorf("expected exactly 1 --v arg, got %d in args: %v", vCount, args)
	}
}

func TestApplyManifestPatches(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}

	patches := []string{`{"spec": {"replicas": 5}}`}
	result, err := applyManifestPatches(objs, patches)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got, _, _ := unstructured.NestedFloat64(result[0].Object, "spec", "replicas")
	if got != 5 {
		t.Errorf("expected replicas 5, got %v", got)
	}
}

func TestApplyManifestPatches_YAML(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}

	patches := []string{"spec:\n  replicas: 7"}
	result, err := applyManifestPatches(objs, patches)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got, _, _ := unstructured.NestedFloat64(result[0].Object, "spec", "replicas")
	if got != 7 {
		t.Errorf("expected replicas 7, got %v", got)
	}
}

func TestApplyTargetedPatches_MergePatch(t *testing.T) {
	deploy := makeDeployment("test-controller-manager")
	cm := makeConfigMap("test-config")
	objs := []unstructured.Unstructured{deploy, cm}

	patches := []PatchConfig{
		{
			Patch:  `{"metadata": {"labels": {"custom": "true"}}}`,
			Target: &PatchSelector{Kind: "Deployment"},
		},
	}

	result, err := applyTargetedPatches(objs, patches)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Deployment should have the label
	labels := result[0].GetLabels()
	if labels["custom"] != "true" {
		t.Errorf("expected custom=true label on Deployment, got %v", labels)
	}

	// ConfigMap should NOT have the label
	cmLabels := result[1].GetLabels()
	if _, ok := cmLabels["custom"]; ok {
		t.Errorf("ConfigMap should not have custom label, got %v", cmLabels)
	}
}

func TestApplyTargetedPatches_RFC6902(t *testing.T) {
	objs := []unstructured.Unstructured{makeDeployment("test-controller-manager")}

	patches := []PatchConfig{
		{
			Patch: `[{"op": "replace", "path": "/spec/replicas", "value": 10}]`,
		},
	}

	result, err := applyTargetedPatches(objs, patches)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got, _, _ := unstructured.NestedFloat64(result[0].Object, "spec", "replicas")
	if got != 10 {
		t.Errorf("expected replicas 10, got %v", got)
	}
}

func TestMatchesTarget(t *testing.T) {
	obj := makeDeployment("test-controller-manager")
	obj.SetLabels(map[string]string{"app": "controller"})

	tests := []struct {
		name   string
		target *PatchSelector
		want   bool
	}{
		{"nil target matches all", nil, true},
		{"kind match", &PatchSelector{Kind: "Deployment"}, true},
		{"kind mismatch", &PatchSelector{Kind: "Service"}, false},
		{"name match", &PatchSelector{Name: "test-controller-manager"}, true},
		{"name mismatch", &PatchSelector{Name: "other"}, false},
		{"label match", &PatchSelector{LabelSelector: "app=controller"}, true},
		{"label mismatch", &PatchSelector{LabelSelector: "app=other"}, false},
		{"group match", &PatchSelector{Group: "apps"}, true},
		{"group mismatch", &PatchSelector{Group: "core"}, false},
		{
			"combined match",
			&PatchSelector{Kind: "Deployment", Name: "test-controller-manager"},
			true,
		},
		{"combined partial mismatch", &PatchSelector{Kind: "Deployment", Name: "other"}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := matchesTarget(&obj, tt.target)
			if got != tt.want {
				t.Errorf("matchesTarget() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildComponentsAlterFn_FullPipeline(t *testing.T) {
	replicas := int64(3)
	verbosity := int64(5)
	addon := ProviderConfig{
		Name:    "helm",
		Version: "v0.2.12",
		Deployment: &DeploymentConfig{
			Replicas: &replicas,
		},
		Manager: &ManagerConfig{
			Verbosity: &verbosity,
		},
		ManifestPatches: []string{
			`{"metadata": {"annotations": {"custom": "annotation"}}}`,
		},
		AdditionalManifests: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: extra\n  namespace: test\ndata:\n  key: val\n",
	}

	alterFn := BuildComponentsAlterFn(addon)
	objs := []unstructured.Unstructured{makeDeployment("helm-controller-manager")}

	result, err := alterFn(objs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Check replicas were set (after JSON roundtrip, int64 becomes float64)
	gotReplicas, _, _ := unstructured.NestedFloat64(result[0].Object, "spec", "replicas")
	if gotReplicas != 3 {
		t.Errorf("expected replicas 3, got %v", gotReplicas)
	}

	// Check verbosity was set on manager container
	containers, _, _ := unstructured.NestedSlice(
		result[0].Object,
		"spec",
		"template",
		"spec",
		"containers",
	)
	cMap := containers[0].(map[string]any)
	args := cMap["args"].([]any)
	foundV := false
	for _, a := range args {
		if a.(string) == "--v=5" {
			foundV = true
		}
	}
	if !foundV {
		t.Errorf("expected --v=5 in args, got %v", args)
	}

	// Check annotation from manifest patch
	annotations := result[0].GetAnnotations()
	if annotations["custom"] != "annotation" {
		t.Errorf("expected custom annotation, got %v", annotations)
	}

	// Check additional manifest was appended
	if len(result) != 2 {
		t.Fatalf("expected 2 objects (deployment + configmap), got %d", len(result))
	}
	if result[1].GetKind() != "ConfigMap" || result[1].GetName() != "extra" {
		t.Errorf(
			"expected additional ConfigMap 'extra', got %s/%s",
			result[1].GetKind(),
			result[1].GetName(),
		)
	}
}

func TestParseMultiDocYAML(t *testing.T) {
	yaml := `apiVersion: v1
kind: ConfigMap
metadata:
  name: first
---
apiVersion: v1
kind: Secret
metadata:
  name: second
`
	objs, err := parseMultiDocYAML([]byte(yaml))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(objs) != 2 {
		t.Fatalf("expected 2 objects, got %d", len(objs))
	}
	if objs[0].GetKind() != "ConfigMap" {
		t.Errorf("expected first object kind ConfigMap, got %s", objs[0].GetKind())
	}
	if objs[1].GetKind() != "Secret" {
		t.Errorf("expected second object kind Secret, got %s", objs[1].GetKind())
	}
}

func TestSetArg_NewArg(t *testing.T) {
	args := []any{"--leader-elect=true"}
	result := setArg(args, "--v", "3")
	if len(result) != 2 {
		t.Fatalf("expected 2 args, got %d", len(result))
	}
	if result[1].(string) != "--v=3" {
		t.Errorf("expected --v=3, got %s", result[1].(string))
	}
}

func TestSetArg_ReplaceExisting(t *testing.T) {
	args := []any{"--leader-elect=true", "--v=1"}
	result := setArg(args, "--v", "5")
	if len(result) != 2 {
		t.Fatalf("expected 2 args, got %d", len(result))
	}
	if result[1].(string) != "--v=5" {
		t.Errorf("expected --v=5, got %s", result[1].(string))
	}
}

func TestCustomProcessor_Process(t *testing.T) {
	proc := newCustomProcessor(
		map[string]string{"MY_VAR": "custom-value"},
		map[string]string{"SECRET_VAR": "secret-value"},
	)

	input := []byte("name: ${MY_VAR}\nsecret: ${SECRET_VAR}")
	result, err := proc.Process(input, func(key string) (string, error) {
		return "default-" + key, nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	s := string(result)
	if s != "name: custom-value\nsecret: secret-value" {
		t.Errorf("unexpected result: %s", s)
	}
}

func TestCustomProcessor_FallsBackToResolver(t *testing.T) {
	proc := newCustomProcessor(
		map[string]string{"MY_VAR": "custom"},
		nil,
	)

	input := []byte("a: ${MY_VAR}\nb: ${OTHER_VAR}")
	result, err := proc.Process(input, func(key string) (string, error) {
		if key == "OTHER_VAR" {
			return "from-resolver", nil
		}
		return "", nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	s := string(result)
	if s != "a: custom\nb: from-resolver" {
		t.Errorf("unexpected result: %s", s)
	}
}

func TestHasCustomizations(t *testing.T) {
	tests := []struct {
		name  string
		addon ProviderConfig
		want  bool
	}{
		{"empty", ProviderConfig{Name: "helm", Version: "v0.2.12"}, false},
		{
			"config vars",
			ProviderConfig{Name: "helm", ConfigVariables: map[string]string{"k": "v"}},
			true,
		},
		{
			"secret vars",
			ProviderConfig{Name: "helm", SecretConfigVariables: map[string]string{"k": "v"}},
			true,
		},
		{"deployment", ProviderConfig{Name: "helm", Deployment: &DeploymentConfig{}}, true},
		{"manager", ProviderConfig{Name: "helm", Manager: &ManagerConfig{}}, true},
		{"additional manifests", ProviderConfig{Name: "helm", AdditionalManifests: "yaml"}, true},
		{"manifest patches", ProviderConfig{Name: "helm", ManifestPatches: []string{"{}"}}, true},
		{"patches", ProviderConfig{Name: "helm", Patches: []PatchConfig{{Patch: "{}"}}}, true},
		{
			"fetch config only",
			ProviderConfig{Name: "helm", FetchConfig: &FetchConfig{Owner: "me"}},
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.addon.HasCustomizations(); got != tt.want {
				t.Errorf("HasCustomizations() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestBuildComponentsAlterFn_NoCustomizations verifies that a no-op alter function
// doesn't modify the input objects.
func TestBuildComponentsAlterFn_NoCustomizations(t *testing.T) {
	addon := ProviderConfig{Name: "helm", Version: "v0.2.12"}
	alterFn := BuildComponentsAlterFn(addon)
	objs := []unstructured.Unstructured{makeDeployment("helm-controller-manager")}

	original, _ := json.Marshal(objs[0].Object)
	result, err := alterFn(objs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	after, _ := json.Marshal(result[0].Object)

	if string(original) != string(after) {
		t.Error("expected no modifications when addon has no customizations")
	}
}

func TestNewCustomizingRepoFactory_KeysByTypeAndName(t *testing.T) {
	ctx := context.Background()
	configClient, err := config.New(ctx, "", config.InjectReader(config.NewMemoryReader()))
	if err != nil {
		t.Fatal(err)
	}
	two, five := int64(2), int64(5)
	customizations := map[ProviderKey]ProviderConfig{
		{ProviderTypeBootstrap, "talos"}: {
			Name:    "talos",
			Type:    ProviderTypeBootstrap,
			Manager: &ManagerConfig{Verbosity: &two},
		},
		{ProviderTypeControlPlane, "talos"}: {
			Name:    "talos",
			Type:    ProviderTypeControlPlane,
			Manager: &ManagerConfig{Verbosity: &five},
		},
	}
	factory := NewCustomizingRepoFactory(configClient, customizations)

	// Pinned tags: a "latest" URL makes clusterctl resolve the release over
	// the network (proxy.golang.org, then the GitHub API, a minute of
	// retries each offline), which wrapping by key does not need.
	bootstrap := config.NewProvider(
		"talos",
		"https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/releases/v0.10.4/bootstrap-components.yaml",
		clusterctlv1.BootstrapProviderType,
	)
	client, err := factory(ctx, clusterctlclient.RepositoryClientFactoryInput{Provider: bootstrap})
	if err != nil {
		t.Fatal(err)
	}
	wrapped, ok := client.(*customizingRepoClient)
	if !ok {
		t.Fatal("bootstrap talos should be wrapped")
	}
	if wrapped.key != (ProviderKey{ProviderTypeBootstrap, "talos"}) {
		t.Errorf("wrapped key = %+v", wrapped.key)
	}

	plain := config.NewProvider(
		"kubeadm",
		"https://github.com/kubernetes-sigs/cluster-api/releases/v1.14.0/bootstrap-components.yaml",
		clusterctlv1.BootstrapProviderType,
	)
	client, err = factory(ctx, clusterctlclient.RepositoryClientFactoryInput{Provider: plain})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := client.(*customizingRepoClient); ok {
		t.Error("kubeadm has no customizations and must not be wrapped")
	}
}
