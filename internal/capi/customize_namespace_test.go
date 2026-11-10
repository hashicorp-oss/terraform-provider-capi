// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"sigs.k8s.io/cluster-api/cmd/clusterctl/client/repository"
)

// recordingComponents is a ComponentsClient that records the options Get
// was called with.
type recordingComponents struct {
	repository.ComponentsClient
	got repository.ComponentsOptions
}

func (r *recordingComponents) Get(
	_ context.Context,
	options repository.ComponentsOptions,
) (repository.Components, error) {
	r.got = options
	return nil, nil
}

// A provider whose components ship no Namespace object (the UniFi IPAM
// provider) is installed into its configured namespace: clusterctl defaults
// the target namespace while reading the components, before any
// alteration, so the namespace has to be in the options it reads them with.
func TestCustomizingComponents_TargetNamespace(t *testing.T) {
	inner := &recordingComponents{}
	c := &customizingComponentsClient{ComponentsClient: inner, namespace: "unifi-ipam-system"}

	if _, err := c.Get(
		context.Background(),
		repository.ComponentsOptions{Version: "v0.5.2"},
	); err != nil {
		t.Fatal(err)
	}
	if inner.got.TargetNamespace != "unifi-ipam-system" || inner.got.Version != "v0.5.2" {
		t.Errorf(
			"options = %+v, want TargetNamespace unifi-ipam-system and the version kept",
			inner.got,
		)
	}

	if _, err := c.Get(
		context.Background(),
		repository.ComponentsOptions{TargetNamespace: "explicit"},
	); err != nil {
		t.Fatal(err)
	}
	if inner.got.TargetNamespace != "explicit" {
		t.Errorf("an explicit target namespace is kept, got %q", inner.got.TargetNamespace)
	}
}

func TestProviderConfig_NamespaceIsACustomization(t *testing.T) {
	if !(ProviderConfig{Name: "unifi", Namespace: "unifi-ipam-system"}).HasCustomizations() {
		t.Error("a target namespace needs the customizing repository client")
	}
}
