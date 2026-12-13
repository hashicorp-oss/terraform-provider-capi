// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func ciliumStack(cni *CiliumCNI) TinkerbellTalosStack {
	return TinkerbellTalosStack{CNI: cni}
}

func ciliumCluster() StackCluster {
	return StackCluster{Name: "talos", Namespace: "tinkerbell"}
}

func TestCiliumCNI_TalosValuesUnderTheUsers(t *testing.T) {
	obj, err := ciliumStack(&CiliumCNI{
		Version:    "1.18.4",
		Repository: "https://helm.cilium.io/",
		Values: `
k8sServicePort: 6443
bgpControlPlane:
  enabled: true
`,
	}).CNIObject(ciliumCluster())
	if err != nil {
		t.Fatal(err)
	}
	if obj == nil {
		t.Fatal("no HelmChartProxy rendered")
	}
	if obj.GetAPIVersion() != "addons.cluster.x-k8s.io/v1alpha1" ||
		obj.GetKind() != "HelmChartProxy" ||
		obj.GetName() != "talos-cilium" ||
		obj.GetNamespace() != "tinkerbell" {
		t.Fatalf("object = %s %s %s/%s",
			obj.GetAPIVersion(), obj.GetKind(), obj.GetNamespace(), obj.GetName())
	}
	spec, _, _ := unstructured.NestedMap(obj.Object, "spec")
	values, _ := spec["valuesTemplate"].(string)
	delete(spec, "valuesTemplate")
	want := map[string]any{
		"clusterSelector": map[string]any{
			"matchLabels": map[string]any{"cluster.x-k8s.io/cluster-name": "talos"},
		},
		"repoURL":     "https://helm.cilium.io/",
		"chartName":   "cilium",
		"version":     "1.18.4",
		"releaseName": "cilium",
		"namespace":   "kube-system",
		"options":     map[string]any{"wait": true, "timeout": "10m0s"},
	}
	if !reflect.DeepEqual(spec, want) {
		t.Errorf("spec =\n%v\nwant\n%v", spec, want)
	}

	var got map[string]any
	if err := yaml.Unmarshal([]byte(values), &got); err != nil {
		t.Fatalf("valuesTemplate is not YAML: %v", err)
	}
	wantValues := map[string]any{
		"kubeProxyReplacement": true,
		"k8sServiceHost":       "localhost",
		// The user's top-level key replaces Talos'.
		"k8sServicePort": float64(6443),
		"cgroup": map[string]any{
			"autoMount": map[string]any{"enabled": false},
			"hostRoot":  "/sys/fs/cgroup",
		},
		"securityContext": map[string]any{
			"privileged": true,
			"capabilities": map[string]any{
				"ciliumAgent": []any{
					"BPF", "CHOWN", "DAC_OVERRIDE", "FOWNER", "IPC_LOCK", "KILL", "NET_ADMIN",
					"NET_RAW", "PERFMON", "SETGID", "SETUID", "SYS_ADMIN", "SYS_RESOURCE",
				},
				"cleanCiliumState": []any{"NET_ADMIN", "SYS_ADMIN", "SYS_RESOURCE"},
			},
		},
		"bgpControlPlane": map[string]any{"enabled": true},
	}
	if !reflect.DeepEqual(got, wantValues) {
		t.Errorf("values =\n%v\nwant\n%v", got, wantValues)
	}
}

func TestCiliumCNI_TalosValuesAlone(t *testing.T) {
	obj, err := ciliumStack(&CiliumCNI{Version: "1.18.4"}).CNIObject(ciliumCluster())
	if err != nil {
		t.Fatal(err)
	}
	values, _, _ := unstructured.NestedString(obj.Object, "spec", "valuesTemplate")
	var got map[string]any
	if err := yaml.Unmarshal([]byte(values), &got); err != nil {
		t.Fatal(err)
	}
	if got["k8sServicePort"] != float64(7445) || got["kubeProxyReplacement"] != true {
		t.Errorf("values = %v", got)
	}
}

// CAAPH's webhook refuses a change of reconcileStrategy on an existing proxy,
// and the proxies talos runs carry none: the CNI leaves it to the default.
func TestCiliumCNI_NoReconcileStrategy(t *testing.T) {
	obj, err := ciliumStack(&CiliumCNI{Version: "1.18.4"}).CNIObject(ciliumCluster())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "reconcileStrategy"); ok {
		t.Error("the HelmChartProxy sets reconcileStrategy")
	}
}

func TestCiliumCNI_RepositoryDefault(t *testing.T) {
	obj, err := ciliumStack(&CiliumCNI{Version: "1.18.4"}).CNIObject(ciliumCluster())
	if err != nil {
		t.Fatal(err)
	}
	if got, _, _ := unstructured.NestedString(
		obj.Object,
		"spec",
		"repoURL",
	); got != "https://helm.cilium.io/" {
		t.Errorf("repoURL = %q", got)
	}
}

func TestCiliumCNI_None(t *testing.T) {
	obj, err := ciliumStack(nil).CNIObject(ciliumCluster())
	if err != nil || obj != nil {
		t.Errorf("CNIObject() = %v, %v; want nil, nil", obj, err)
	}
}

func TestCiliumCNI_RefusesValuesThatAreNotAMap(t *testing.T) {
	_, err := ciliumStack(
		&CiliumCNI{Version: "1.18.4", Values: "- a\n- b\n"},
	).CNIObject(ciliumCluster())
	if err == nil {
		t.Error("a YAML list renders as values")
	}
}
