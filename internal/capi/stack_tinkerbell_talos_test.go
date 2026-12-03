// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// liveTalosFixture is the live talos Cluster, its ClusterClass and templates
// (testdata/live/talos/class.yaml, proof S1), read the way an import reads
// them, plus the raw objects.
func liveTalosFixture(t *testing.T) (*LiveCluster, []*unstructured.Unstructured) {
	t.Helper()
	objs := liveTalosObjects(t)
	client, _ := newFakeObjectClient(t, runtimeObjects(objs)...)
	live, err := readLiveCluster(
		context.Background(),
		client,
		talosLiveCatalog(t),
		"tinkerbell",
		"talos",
	)
	if err != nil {
		t.Fatal(err)
	}
	return live, liveTalosObjects(t)
}

func liveTalosObjects(t *testing.T) []*unstructured.Unstructured {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "live", "talos", "class.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	objs, err := DecodeDocuments(data)
	if err != nil {
		t.Fatal(err)
	}
	return objs
}

// talosLiveCatalog is the kind catalog of the providers talos runs; the
// fixtures' contract labels and served versions match the live CRDs.
func talosLiveCatalog(t *testing.T) *KindCatalog {
	t.Helper()
	return NewKindCatalog(loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"))
}

func TestLiveTalosFixture_Imports(t *testing.T) {
	live, _ := liveTalosFixture(t)
	in, err := live.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	if in.ClassSpec == nil {
		t.Fatal("the fixture imported without a class")
	}
	if got := len(in.ClassSpec.Variables); got != 5 {
		t.Errorf("class variables = %d, want 5", got)
	}
	classes := make([]string, 0, len(in.ClassSpec.Workers))
	for name := range in.ClassSpec.Workers {
		classes = append(classes, name)
	}
	slices.Sort(classes)
	if want := []string{"amd64", "amd64_amd", "amd64_intel"}; !slices.Equal(classes, want) {
		t.Errorf("worker classes = %v, want %v", classes, want)
	}
	// The cluster template, the control plane's template and machine
	// template, and a machine and a config template per worker class.
	if got := len(in.Recorded); got != 9 {
		t.Errorf("recorded templates = %d, want 9: %v", got, in.Recorded)
	}
}

func TestLiveTalosFixture_CarriesNoValues(t *testing.T) {
	for _, o := range liveTalosObjects(t) {
		data, err := json.Marshal(o.Object)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "-----BEGIN") {
			t.Errorf("%s %s carries PEM", o.GetKind(), o.GetName())
		}
		if o.GetKind() != "Cluster" {
			continue
		}
		vars, _, _ := unstructured.NestedSlice(o.Object, "spec", "topology", "variables")
		mds, _, _ := unstructured.NestedSlice(
			o.Object,
			"spec",
			"topology",
			"workers",
			"machineDeployments",
		)
		for _, md := range mds {
			entry, _ := md.(map[string]any)
			overrides, _, _ := unstructured.NestedSlice(entry, "variables", "overrides")
			vars = append(vars, overrides...)
		}
		if len(vars) == 0 {
			t.Error("the Cluster carries no topology variables: the check proves nothing")
		}
		for _, v := range vars {
			variable, _ := v.(map[string]any)
			if variable["value"] != "redacted" {
				t.Errorf("topology variable %v has a value", variable["name"])
			}
		}
	}
}
