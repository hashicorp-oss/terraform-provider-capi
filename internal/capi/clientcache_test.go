// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	metadatafake "k8s.io/client-go/metadata/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

// A connection is identified by its host and every credential field: the
// same cluster reached as the same identity shares its clients, anything
// else does not.
func TestFingerprint(t *testing.T) {
	base := func() *rest.Config {
		return &rest.Config{
			Host: "https://10.0.0.1:6443",
			TLSClientConfig: rest.TLSClientConfig{
				CAData:   []byte("ca"),
				CertData: []byte("cert"),
				KeyData:  []byte("key"),
			},
		}
	}
	first, second := Fingerprint(base()), Fingerprint(base())
	if first != second {
		t.Error("equal configs must share a fingerprint")
	}
	for name, change := range map[string]func(*rest.Config){
		"host":        func(c *rest.Config) { c.Host = "https://10.0.0.2:6443" },
		"ca":          func(c *rest.Config) { c.CAData = []byte("other") },
		"cert":        func(c *rest.Config) { c.CertData = []byte("other") },
		"key":         func(c *rest.Config) { c.KeyData = []byte("other") },
		"token":       func(c *rest.Config) { c.BearerToken = "t" },
		"user":        func(c *rest.Config) { c.Username, c.Password = "u", "p" },
		"impersonate": func(c *rest.Config) { c.Impersonate.UserName = "admin" },
		"insecure":    func(c *rest.Config) { c.Insecure = true },
	} {
		c := base()
		change(c)
		if Fingerprint(c) == first {
			t.Errorf("a different %s must not share a fingerprint", name)
		}
	}
}

// Two clients of one connection share its clients and mapper; a provider
// change drops the connection; a different connection is another entry.
func TestClientCache_SharesConnections(t *testing.T) {
	cache := NewClientCache()
	a := &Cluster{Name: "a", RESTConfig: &rest.Config{Host: "https://10.0.0.1:6443"}}
	first, err := cache.connection(a)
	if err != nil {
		t.Fatal(err)
	}
	second, err := cache.connection(&Cluster{Name: "a-again", RESTConfig: a.RESTConfig})
	if err != nil {
		t.Fatal(err)
	}
	if first != second || cache.Len() != 1 {
		t.Error("the same connection must share one entry")
	}
	other, err := cache.connection(&Cluster{
		Name:       "b",
		RESTConfig: &rest.Config{Host: "https://10.0.0.1:6443", BearerToken: "x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if other == first || cache.Len() != 2 {
		t.Error("another identity on the same host is another connection")
	}
	cache.Invalidate(a)
	if cache.Len() != 1 {
		t.Errorf("Invalidate must drop the entry, %d left", cache.Len())
	}
	if again, _ := cache.connection(a); again == first {
		t.Error("a dropped connection is rebuilt")
	}
}

// testCRD is a provider CRD as the dynamic fake serves it.
func testCRD(name, group, label, kind, rv string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata": map[string]any{
			"name":            name,
			"resourceVersion": rv,
			"labels":          map[string]any{providerLabel: label},
		},
		"spec": map[string]any{
			"group": group,
			"names": map[string]any{"kind": kind, "plural": name},
			"versions": []any{
				map[string]any{"name": "v1beta2", "served": true, "storage": true},
			},
		},
	}}
	return obj
}

func crdMetadata(name, label, rv string) *metav1.PartialObjectMetadata {
	return &metav1.PartialObjectMetadata{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "apiextensions.k8s.io/v1",
			Kind:       "CustomResourceDefinition",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			ResourceVersion: rv,
			Labels:          map[string]string{providerLabel: label},
		},
	}
}

const (
	coreCRDName   = "clusters.cluster.x-k8s.io"
	dockerCRDName = "dockerclusters.infrastructure.cluster.x-k8s.io"
)

// The catalog is read in full once, then revalidated by a metadata-only
// list of the CRDs: unchanged resourceVersions reuse it, a changed one (a
// provider upgrade) reads the CRDs again.
func TestClientCache_CatalogRevalidatesByMetadata(t *testing.T) {
	ctx := context.Background()
	client, dyn := newFakeObjectClient(
		t,
		testCRD(coreCRDName, "cluster.x-k8s.io", "cluster-api", "Cluster", "1"),
		testCRD(
			dockerCRDName,
			"infrastructure.cluster.x-k8s.io",
			"infrastructure-docker",
			"DockerCluster",
			"1",
		),
	)
	scheme := metadatafake.NewTestScheme()
	_ = metav1.AddMetaToScheme(scheme)
	meta := metadatafake.NewSimpleMetadataClient(
		scheme,
		crdMetadata(coreCRDName, "cluster-api", "1"),
		crdMetadata(dockerCRDName, "infrastructure-docker", "1"),
	)
	cn := &connection{dyn: client.dyn, meta: meta}
	fullLists := func() int {
		n := 0
		for _, a := range dyn.Actions() {
			if a.GetVerb() == "list" && a.GetResource().Resource == "customresourcedefinitions" {
				n++
			}
		}
		return n
	}
	for i := 0; i < 2; i++ {
		catalog, err := cn.kinds(ctx, "mgmt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := catalog.ByKind("DockerCluster"); err != nil {
			t.Fatal(err)
		}
	}
	if fullLists() != 1 {
		t.Errorf(
			"full CRD lists = %d, want one (the second call revalidated by metadata)",
			fullLists(),
		)
	}

	// A CRD changed: the next call reads the CRDs again.
	meta.PrependReactor(
		"list",
		"customresourcedefinitions",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			list := &metav1.PartialObjectMetadataList{}
			list.Items = []metav1.PartialObjectMetadata{
				*crdMetadata(coreCRDName, "cluster-api", "1"),
				*crdMetadata(dockerCRDName, "infrastructure-docker", "2"),
			}
			return true, list, nil
		},
	)
	if _, err := cn.kinds(ctx, "mgmt"); err != nil {
		t.Fatal(err)
	}
	if fullLists() != 2 {
		t.Errorf("full CRD lists = %d, want two after a resourceVersion change", fullLists())
	}

	// Without a metadata client (a fake) nothing is cached.
	plain := &connection{dyn: client.dyn}
	for i := 0; i < 2; i++ {
		if _, err := plain.kinds(ctx, "mgmt"); err != nil {
			t.Fatal(err)
		}
	}
	if fullLists() != 4 {
		t.Errorf(
			"full CRD lists = %d, want every call to list without a metadata client",
			fullLists(),
		)
	}
}
