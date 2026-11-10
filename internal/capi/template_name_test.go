// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"regexp"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// rfc1123Subdomain is what the API server accepts as an object name.
var rfc1123Subdomain = regexp.MustCompile(
	`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`,
)

// A worker class named amd64_amd renders a template the API server accepts:
// talos's classes are named so, and a fresh create (a pivot) generates the
// names, where an import keeps the live ones.
func TestTemplateObject_NameIsAValidObjectName(t *testing.T) {
	gvk := schema.GroupVersionKind{
		Group:   "infrastructure.cluster.x-k8s.io",
		Version: "v1beta2",
		Kind:    "TinkerbellMachineTemplate",
	}
	obj, rec, err := TemplateObject(
		gvk,
		"tinkerbell",
		"talos-amd64_AMD",
		"talos",
		map[string]any{},
		RecordedTemplate{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(obj.GetName(), "talos-amd64-amd-") ||
		!rfc1123Subdomain.MatchString(obj.GetName()) {
		t.Errorf("name %q is not a valid object name with the sanitized base", obj.GetName())
	}
	if rec.Name != obj.GetName() {
		t.Errorf("recorded %q, rendered %q", rec.Name, obj.GetName())
	}

	// A name an import recorded is kept as it is while the spec matches.
	kept, _, err := TemplateObject(
		gvk,
		"tinkerbell",
		"talos-amd64_amd",
		"talos",
		map[string]any{},
		rec,
	)
	if err != nil {
		t.Fatal(err)
	}
	if kept.GetName() != rec.Name {
		t.Errorf("recorded name not kept: %q", kept.GetName())
	}
}

func TestObjectNameBase(t *testing.T) {
	for in, want := range map[string]string{
		"talos-control-plane": "talos-control-plane",
		"talos-amd64_amd":     "talos-amd64-amd",
		"Talos-Workers.x":     "talos-workers.x",
	} {
		if got := objectNameBase(in); got != want {
			t.Errorf("objectNameBase(%q) = %q, want %q", in, got, want)
		}
	}
}
