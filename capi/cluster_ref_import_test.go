// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A selector names its cluster by the cluster-name label, alone or next to
// other labels; without one, the single cluster it matches is the cluster.
func TestImportedSelectorCluster(t *testing.T) {
	for name, c := range map[string]struct {
		selector map[string]string
		matching []string
		want     string
	}{
		"name label":            {map[string]string{clusterNameLabel: "prod"}, nil, "prod"},
		"name label and more":   {map[string]string{clusterNameLabel: "prod", "a": "b"}, nil, "prod"},
		"label wins over match": {map[string]string{clusterNameLabel: "prod"}, []string{"x"}, "prod"},
		"one match":             {map[string]string{"cni": "cilium"}, []string{"prod"}, "prod"},
		"several matches":       {map[string]string{"cni": "cilium"}, []string{"a", "b"}, ""},
		"no match":              {map[string]string{"cni": "cilium"}, nil, ""},
	} {
		if got := importedSelectorCluster(c.selector, c.matching); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// An imported object's cluster is read from the object: its label, a
// Cluster that owns it, an owner's label, or (a claimed Tinkerbell
// Hardware) the claiming machine's label. Nothing on the object names no
// cluster, whatever else is in the namespace.
func TestImportedObjectCluster(t *testing.T) {
	ctx := context.Background()
	hardwareGVK := gvkFor(capi.HardwareAPIVersion, capi.HardwareKind)
	machineGVK := gvkFor("infrastructure.cluster.x-k8s.io/v1beta1", "TinkerbellMachine")
	clusterGVK := gvkFor("cluster.x-k8s.io/v1beta2", "Cluster")
	client, _ := fakeObjectClient(t, hardwareGVK, machineGVK, clusterGVK)
	client = client.WithKindResolver(&countingResolver{
		catalog: capi.NewKindCatalog([]apiextv1.CustomResourceDefinition{
			testCRD(
				"clusters.cluster.x-k8s.io",
				"cluster.x-k8s.io",
				"Cluster",
				"clusters",
				"cluster-api",
				"v1beta2",
			),
			testCRD(
				"tinkerbellmachines.infrastructure.cluster.x-k8s.io",
				"infrastructure.cluster.x-k8s.io",
				"TinkerbellMachine",
				"tinkerbellmachines",
				"infrastructure-tinkerbell",
				"v1beta1",
			),
		}),
	})
	object := func(
		gvkAPIVersion, kind, name string,
		labels map[string]string,
		owners ...map[string]any,
	) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": gvkAPIVersion,
			"kind":       kind,
			"metadata":   map[string]any{"name": name, "namespace": "tinkerbell"},
		}}
		obj.SetLabels(labels)
		if len(owners) > 0 {
			refs := make([]any, 0, len(owners))
			for _, o := range owners {
				refs = append(refs, o)
			}
			obj.Object["metadata"].(map[string]any)["ownerReferences"] = refs //nolint:forcetypeassert // built above
		}
		return obj
	}
	// The only Cluster in the namespace, and a machine of it.
	for _, seed := range []*unstructured.Unstructured{
		object("cluster.x-k8s.io/v1beta2", "Cluster", "talos", nil),
		object(
			"infrastructure.cluster.x-k8s.io/v1beta1", "TinkerbellMachine", "talos-cp-1",
			map[string]string{clusterNameLabel: "talos"},
		),
	} {
		if _, err := client.Apply(ctx, seed, false); err != nil {
			t.Fatal(err)
		}
	}
	hardware := func(labels map[string]string, owners ...map[string]any) *unstructured.Unstructured {
		return object(capi.HardwareAPIVersion, capi.HardwareKind, "nuc", labels, owners...)
	}
	owner := func(apiVersion, kind, name string) map[string]any {
		return map[string]any{"apiVersion": apiVersion, "kind": kind, "name": name, "uid": "u"}
	}
	for name, c := range map[string]struct {
		obj  *unstructured.Unstructured
		want string
	}{
		"label": {hardware(map[string]string{clusterNameLabel: "edge"}), "edge"},
		"owned by a Cluster": {
			hardware(nil, owner("cluster.x-k8s.io/v1beta2", "Cluster", "talos")), "talos",
		},
		"owner's label": {
			hardware(nil, owner(
				"infrastructure.cluster.x-k8s.io/v1beta1", "TinkerbellMachine", "talos-cp-1",
			)),
			"talos",
		},
		"claimed hardware": {
			hardware(map[string]string{
				capi.HardwareOwnerNameLabel:      "talos-cp-1",
				capi.HardwareOwnerNamespaceLabel: "tinkerbell",
			}),
			"talos",
		},
		"claimed by a machine that is gone": {
			hardware(map[string]string{capi.HardwareOwnerNameLabel: "gone"}), "",
		},
		"nothing on the object": {hardware(nil), ""},
	} {
		if got := importedObjectCluster(ctx, client, c.obj); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}

	// A Hardware no machine has claimed names its cluster in an annotation:
	// CAPT selects Hardware by its own labels.
	annotated := hardware(nil)
	annotated.SetAnnotations(map[string]string{clusterNameLabel: "talos"})
	if got := importedObjectCluster(ctx, client, annotated); got != "talos" {
		t.Errorf("annotation: %q, want talos", got)
	}

	// capi_object's last resort: the one Cluster of the namespace, and no
	// name where there is none or more than one.
	if got := soleCluster(ctx, client, "tinkerbell"); got != "talos" {
		t.Errorf("sole cluster = %q, want talos", got)
	}
	if got := soleCluster(ctx, client, "elsewhere"); got != "" {
		t.Errorf("sole cluster of an empty namespace = %q", got)
	}
	if _, err := client.Apply(
		ctx,
		object("cluster.x-k8s.io/v1beta2", "Cluster", "edge", nil),
		false,
	); err != nil {
		t.Fatal(err)
	}
	if got := soleCluster(ctx, client, "tinkerbell"); got != "" {
		t.Errorf("sole cluster among two = %q", got)
	}
}

// stubSelfHostedCluster answers the lookups an import makes about the
// cluster it runs on: whether it manages itself through the import's
// connection (self) and through a certificate derived from its root
// credential (proven), that credential, and its endpoint.
func stubSelfHostedCluster(
	t *testing.T,
	self, proven bool,
	secrets map[string]string,
	endpoint string,
) {
	t.Helper()
	prevSelf, prevRead, prevEndpoint := managesItselfAt, readRootSecretsAt, clusterEndpointAt
	checks := 0
	managesItselfAt = func(context.Context, string, string, string) (bool, error) {
		if checks++; checks == 1 {
			return self, nil
		}
		return proven, nil
	}
	readRootSecretsAt = func(
		context.Context, *capi.Manager, string, string, string,
	) (map[string]string, error) {
		return secrets, nil
	}
	clusterEndpointAt = func(context.Context, string, string, string) (string, error) {
		return endpoint, nil
	}
	importedConnections.Clear()
	t.Cleanup(func() {
		managesItselfAt, readRootSecretsAt, clusterEndpointAt = prevSelf, prevRead, prevEndpoint
		importedConnections.Clear()
	})
}

// An import of an object of a cluster that manages itself records the
// reference capi_cluster exports for that cluster: its endpoint and root
// secrets, not the kubeconfig the import ran on, so a configuration passing
// capi_cluster.<name>.ref plans no change of `cluster`.
func TestBuildClusterRef_RecordsTheSelfHostedConnection(t *testing.T) {
	ctx := context.Background()
	crt, key := testClusterCA(t)
	root := map[string]string{"dev-ca/tls.crt": crt, "dev-ca/tls.key": key}
	imported := nullConnection()
	imported.Kubeconfig = types.StringValue(twoContextKubeconfig)

	stubSelfHostedCluster(t, true, true, root, "https://10.0.0.100:6443")
	ref, d := buildClusterRef(ctx, types.StringValue("dev"), "default", imported)
	if d.HasError() {
		t.Fatal(d)
	}

	// What capi_cluster exports once it has captured the same credential.
	state := storedExternalCluster(t)
	withCaptured(t, &state, root)
	want, d := refValue(ctx, &state)
	if d.HasError() {
		t.Fatal(d)
	}
	if !ref.Equal(want) {
		t.Errorf("imported cluster = %v\nwant capi_cluster's ref %v", ref, want)
	}

	// Anything short of a proven credential keeps the import's connection,
	// and so does an object that names no cluster.
	plain, d := types.ObjectValueFrom(ctx, connectionAttrTypes(), imported)
	if d.HasError() {
		t.Fatal(d)
	}
	for name, c := range map[string]struct {
		stub    func()
		cluster types.String
	}{
		"managed from elsewhere": {
			func() { stubSelfHostedCluster(t, false, true, root, "https://10.0.0.100:6443") },
			types.StringValue("dev"),
		},
		"no root credential": {
			func() { stubSelfHostedCluster(t, true, true, nil, "https://10.0.0.100:6443") },
			types.StringValue("dev"),
		},
		"no endpoint": {
			func() { stubSelfHostedCluster(t, true, true, root, "") },
			types.StringValue("dev"),
		},
		"unproven": {
			func() { stubSelfHostedCluster(t, true, false, root, "https://10.0.0.100:6443") },
			types.StringValue("dev"),
		},
		"no cluster named": {
			func() { stubSelfHostedCluster(t, true, true, root, "https://10.0.0.100:6443") },
			types.StringNull(),
		},
	} {
		c.stub()
		ref, d := buildClusterRef(ctx, c.cluster, "default", imported)
		if d.HasError() {
			t.Fatal(d)
		}
		if got := ref.Attributes()["connection"]; !got.Equal(plain) {
			t.Errorf("%s: connection = %v, want the import's own", name, got)
		}
	}
}
