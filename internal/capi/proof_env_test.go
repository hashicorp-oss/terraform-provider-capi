// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

func writeKubeconfig(t *testing.T, currentContext string) string {
	t.Helper()
	cfg := `apiVersion: v1
kind: Config
clusters:
- name: c
  cluster: {server: "https://127.0.0.1:6443"}
users:
- name: u
  user: {token: x}
contexts:
- name: admin@talos
  context: {cluster: c, user: u}
- name: kind-clustarr
  context: {cluster: c, user: u}
- name: kind-capi-proof
  context: {cluster: c, user: u}
current-context: "` + currentContext + `"
`
	p := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCheckProofContext(t *testing.T) {
	cases := []struct {
		context string
		ok      bool
	}{
		{context: "kind-capi-proof", ok: true},
		{context: "admin@talos"},
		{context: "kind-clustarr"},
		{context: ""},
	}
	for _, c := range cases {
		t.Run(c.context, func(t *testing.T) {
			err := checkProofContext(writeKubeconfig(t, c.context))
			if c.ok {
				if err != nil {
					t.Fatalf("refused the proof cluster: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("accepted context %q", c.context)
			}
			if c.context != "" && !strings.Contains(err.Error(), c.context) {
				t.Errorf("error %q does not name context %q", err, c.context)
			}
		})
	}
	if err := checkProofContext(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("accepted a missing kubeconfig")
	}
}

// Proof tests (docs/superpowers/plans/2026-12-03-cluster-and-node-pools-proofs.md)
// run against a local kind + CAPD management cluster, never anything else:
// CAPI_PROOF_KUBECONFIG names its kubeconfig, whose current context must be
// kind-capi-proof. Unset, they skip.
const (
	proofKubeconfigEnv = "CAPI_PROOF_KUBECONFIG"
	proofContext       = "kind-capi-proof"
)

// checkProofContext refuses any kubeconfig whose current context is not the
// proof cluster's.
func checkProofContext(path string) error {
	cfg, err := clientcmd.LoadFromFile(path)
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if cfg.CurrentContext != proofContext {
		return fmt.Errorf(
			"%s: current context %q is not %q: proof tests run only on the kind proof cluster",
			path, cfg.CurrentContext, proofContext,
		)
	}
	return nil
}

func proofKubeconfig(t *testing.T) string {
	t.Helper()
	p := os.Getenv(proofKubeconfigEnv)
	if p == "" {
		t.Skipf("set %s to the kind-capi-proof kubeconfig to run proof tests", proofKubeconfigEnv)
	}
	if err := checkProofContext(p); err != nil {
		t.Fatal(err)
	}
	return p
}

// proofAdminConfig is the proof cluster's admin connection.
func proofAdminConfig(t *testing.T) *rest.Config {
	t.Helper()
	cfg, err := clientcmd.BuildConfigFromFlags("", proofKubeconfig(t))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func proofClient(t *testing.T, cfg *rest.Config, manager string) *ObjectClient {
	t.Helper()
	c, err := NewObjectClient(&Cluster{Name: "capi-proof", RESTConfig: cfg}, manager)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// proofGVK is a core Cluster API kind at the version the proof cluster serves.
func proofGVK(t *testing.T, c *ObjectClient, kind string) schema.GroupVersionKind {
	t.Helper()
	catalog, err := c.Catalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	core, err := catalog.CoreVersion()
	if err != nil {
		t.Fatal(err)
	}
	return schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: core, Kind: kind}
}

// proofNamespace creates a namespace for this test; cleanup deletes every
// Cluster in it, waits for each to go (so CAPD removes its containers), then
// deletes the namespace.
func proofNamespace(t *testing.T, c *ObjectClient) string {
	t.Helper()
	sum := sha256.Sum256([]byte(t.Name()))
	ns := "proof-" + hex.EncodeToString(sum[:])[:8]
	nsObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": ns},
	}}
	// A previous run's namespace of the same name may still be terminating.
	nsGVK := schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}
	if live, err := c.Get(
		context.Background(),
		nsGVK,
		"",
		ns,
	); err == nil &&
		live.GetDeletionTimestamp() != nil {
		if err := c.WaitForDeletion(context.Background(), nsGVK, "", ns,
			WaitOptions{Timeout: 3 * time.Minute}); err != nil {
			t.Fatalf("namespace %s from a previous run is still terminating: %v", ns, err)
		}
	}
	if _, err := c.Apply(context.Background(), nsObj, true); err != nil {
		t.Fatal(err)
	}
	clusterGVK := proofGVK(t, c, "Cluster")
	dyn, err := dynamic.NewForConfig(proofAdminConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	clusterGVR := clusterGVK.GroupVersion().WithResource("clusters")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
		defer cancel()
		clusters, err := c.List(ctx, clusterGVK, ns, "")
		if err != nil {
			t.Errorf("cleanup: listing Clusters in %s: %v", ns, err)
		}
		for _, cl := range clusters {
			// Background propagation, not ObjectClient.Delete's foreground:
			// foreground lets the garbage collector delete the DockerCluster
			// alongside the machines, and CAPD then never releases a
			// DockerMachine ("DockerCluster is not available yet"). Retried:
			// the Cluster API webhook is briefly away while its controller
			// restarts on a loaded machine.
			background := meta_v1.DeletePropagationBackground
			var err error
			for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(5 * time.Second) {
				err = dyn.Resource(clusterGVR).Namespace(ns).Delete(ctx, cl.GetName(),
					meta_v1.DeleteOptions{PropagationPolicy: &background})
				if err == nil || apierrors.IsNotFound(err) || time.Now().After(deadline) {
					break
				}
			}
			if err != nil && !apierrors.IsNotFound(err) {
				t.Errorf("cleanup: deleting Cluster %s: %v", cl.GetName(), err)
				continue
			}
			if err := c.WaitForDeletion(ctx, clusterGVK, ns, cl.GetName(),
				WaitOptions{Timeout: 10 * time.Minute}); err != nil {
				t.Errorf("cleanup: Cluster %s/%s still there: %v", ns, cl.GetName(), err)
			}
		}
		if err := c.Delete(ctx, nsGVK, "", ns); err != nil {
			t.Errorf("cleanup: deleting namespace %s: %v", ns, err)
		}
	})
	return ns
}

// preCommandsPatch is the class's one worker patch, selecting the worker
// classes selector names; none without a selector (the ClusterClass webhook
// refuses a selector that matches no worker class).
func preCommandsPatch(selector []string) []any {
	if len(selector) == 0 {
		return nil
	}
	return []any{map[string]any{
		"name": "preCommands",
		"definitions": []any{map[string]any{
			"selector": map[string]any{
				"apiVersion": "bootstrap.cluster.x-k8s.io/v1beta2",
				"kind":       "KubeadmConfigTemplate",
				"matchResources": map[string]any{
					"machineDeploymentClass": map[string]any{"names": stringsToAny(selector)},
				},
			},
			"jsonPatches": []any{map[string]any{
				"op":        "add",
				"path":      "/spec/template/spec/preKubeadmCommands",
				"valueFrom": map[string]any{"variable": "preCommands"},
			}},
		}},
	}}
}

// proofDockerClass is a docker/kubeadm class-mode cluster "proof" in ns: one
// variable, preCommands, patched into the KubeadmConfigTemplate of the
// worker classes selector names (no patch for a nil selector), and a worker
// class per name in workers.
func proofDockerClass(ns string, selector []string, workers ...string) GenerateOptions {
	providers := ProviderSet{}
	providers.Add(ProviderConfig{Name: "docker", Type: ProviderTypeInfrastructure})
	providers.Add(ProviderConfig{Name: "kubeadm", Type: ProviderTypeControlPlane})
	providers.Add(ProviderConfig{Name: "kubeadm", Type: ProviderTypeBootstrap})
	classes := map[string]WorkerClassSpec{}
	for _, w := range workers {
		classes[w] = proofWorkerClass()
	}
	return GenerateOptions{
		ClusterName:       "proof",
		Namespace:         ns,
		KubernetesVersion: "v1.37.0",
		Providers:         providers,
		Network: NetworkConfig{
			PodCIDRs:      []string{"192.168.0.0/16"},
			ServiceCIDRs:  []string{"10.128.0.0/12"},
			ServiceDomain: "cluster.local",
		},
		Infrastructure: InfrastructureSpec{Provider: "docker"},
		ControlPlane: ControlPlaneSpec{
			Provider:     "kubeadm",
			Replicas:     new(int64(1)),
			TemplateSpec: map[string]any{},
			// A KubeadmControlPlaneTemplate needs a non-empty kubeadmConfigSpec.
			Spec: map[string]any{"kubeadmConfigSpec": map[string]any{
				"clusterConfiguration": map[string]any{"apiServer": map[string]any{
					"certSANs": []any{"localhost", "127.0.0.1", "0.0.0.0", "host.docker.internal"},
				}},
			}},
		},
		Class: &ClassSpec{
			Variables: []any{map[string]any{
				"name":     "preCommands",
				"required": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{
					"type": "array", "items": map[string]any{"type": "string"},
				}},
			}},
			Patches: preCommandsPatch(selector),
			Workers: classes,
		},
		Variables: map[string]any{"preCommands": []any{"echo proof"}},
	}
}

// proofWorkerClass is a docker/kubeadm worker class; a KubeadmConfigTemplate
// spec needs at least one property.
func proofWorkerClass() WorkerClassSpec {
	return WorkerClassSpec{
		MachineSpec:   map[string]any{},
		BootstrapSpec: map[string]any{"format": "cloud-config"},
	}
}

func proofRender(t *testing.T, opts GenerateOptions) []*unstructured.Unstructured {
	t.Helper()
	mgmt := &Cluster{
		Name:           "capi-proof",
		KubeconfigPath: proofKubeconfig(t),
		RESTConfig:     proofAdminConfig(t),
	}
	out, err := NewManifestGenerator(NewCRDKindResolver()).Render(context.Background(), mgmt, opts)
	if err != nil {
		t.Fatal(err)
	}
	objs, err := DecodeDocuments(out.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	return objs
}

// applyAll applies objs in order under c's manager, retrying each for up to a
// minute: the Cluster webhook refuses a Cluster until its ClusterClass has
// been reconciled.
func applyAll(t *testing.T, c *ObjectClient, objs []*unstructured.Unstructured) {
	t.Helper()
	for _, o := range objs {
		var err error
		for deadline := time.Now().Add(time.Minute); ; {
			if _, err = c.Apply(
				context.Background(),
				o,
				false,
			); err == nil ||
				time.Now().After(deadline) {
				break
			}
			time.Sleep(3 * time.Second)
		}
		if err != nil {
			t.Fatalf("applying %s %s: %v", o.GetKind(), o.GetName(), err)
		}
	}
}

// objectsOfKind is the objects of a kind among objs.
func objectsOfKind(objs []*unstructured.Unstructured, kind string) []*unstructured.Unstructured {
	var out []*unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() == kind {
			out = append(out, o)
		}
	}
	return out
}

// topologyEntry is the Cluster apply naming one topology worker entry
// (capi/machine_deployment_render.go renders the same shape).
func topologyEntry(
	clusterGVK schema.GroupVersionKind,
	ns, cluster, name, class string,
	replicas int64,
	overrides map[string]any,
) *unstructured.Unstructured {
	entry := map[string]any{"name": name, "class": class, "replicas": replicas}
	if len(overrides) > 0 {
		var list []any
		for k, v := range overrides {
			list = append(list, map[string]any{"name": k, "value": v})
		}
		entry["variables"] = map[string]any{"overrides": list}
	}
	return topologyApply(clusterGVK, ns, cluster, entry)
}

// topologyApply is a Cluster apply carrying only the given topology worker
// entries; none releases the entry the applying manager owned.
func topologyApply(
	clusterGVK schema.GroupVersionKind,
	ns, cluster string,
	entries ...any,
) *unstructured.Unstructured {
	if entries == nil {
		entries = []any{}
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": cluster, "namespace": ns},
		"spec": map[string]any{"topology": map[string]any{
			"workers": map[string]any{"machineDeployments": entries},
		}},
	}}
	obj.SetGroupVersionKind(clusterGVK)
	return obj
}

// waitUntil polls cond every 5s until it holds or timeout passes.
func waitUntil(t *testing.T, timeout time.Duration, what string, cond func() (bool, error)) {
	t.Helper()
	var last error
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(5 * time.Second) {
		ok, err := cond()
		if ok {
			return
		}
		last = err
	}
	t.Fatalf("waiting %s for %s: last error %v", timeout, what, last)
}

// machineDeployment is the MachineDeployment the topology realised for entry
// name, nil while there is none.
func machineDeployment(t *testing.T, c *ObjectClient, ns, name string) *unstructured.Unstructured {
	t.Helper()
	mds, err := c.List(context.Background(), proofGVK(t, c, "MachineDeployment"), ns,
		"topology.cluster.x-k8s.io/deployment-name="+name)
	if err != nil || len(mds) == 0 {
		return nil
	}
	return &mds[0]
}
