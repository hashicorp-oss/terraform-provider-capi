// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

//go:embed templates/tinkerbell-talos-install.yaml
var tinkerbellTalosInstallTask []byte

// talosConfigURL is where an installed machine fetches its Talos machine
// configuration: Tinkerbell renders it per machine (tootles serves the
// user data by the Hardware's lookupID), so it is the same for every cluster.
const talosConfigURL = "{{ .metadata_url }}/nocloud/{{ .hardware.spec.instance.lookupID }}/user-data"

// TinkerbellActions is the image repository and tag of the Talos Tinkerbell
// actions (taloscmdline, talosmeta) the install Task runs.
type TinkerbellActions struct {
	Repository string
	Tag        string
}

// InstallTaskObject is the stack's install Task, which every machine template
// names by taskRef: editing it never renames a template, so it rolls nothing.
func (s TinkerbellTalosStack) InstallTaskObject(c StackCluster) (unstructured.Unstructured, error) {
	if s.Actions.Repository == "" || s.Actions.Tag == "" {
		return unstructured.Unstructured{}, errors.New(
			"the tinkerbell_talos stack needs tinkerbell.actions (repository and tag) for its install Task",
		)
	}
	name := s.InstallTask
	if name == "" {
		name = c.Name + "-install"
	}
	return renderInstallTask(tinkerbellTalosInstallTask, map[string]string{
		"name":               name,
		"namespace":          c.Namespace,
		"actions_repository": s.Actions.Repository,
		"actions_tag":        s.Actions.Tag,
		"talos_config_url":   talosConfigURL,
	})
}

// templateVariable is a ${name} value, as Terraform's templatefile wrote
// them; Tinkerbell's Go templates use bare $name, which is left alone.
var templateVariable = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

// renderInstallTask fills the template's ${name} values from vars and
// decodes the one document; Tinkerbell's own {{ }} directives stay verbatim.
// A ${name} vars does not carry is an error, never an empty string.
func renderInstallTask(template []byte, vars map[string]string) (unstructured.Unstructured, error) {
	var unknown []string
	filled := templateVariable.ReplaceAllStringFunc(string(template), func(m string) string {
		key := m[2 : len(m)-1]
		v, ok := vars[key]
		if !ok {
			unknown = append(unknown, key)
		}
		return v
	})
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return unstructured.Unstructured{}, fmt.Errorf(
			"install Task template: unknown variables %v", slices.Compact(unknown),
		)
	}
	objs, err := DecodeDocuments([]byte(filled))
	if err != nil {
		return unstructured.Unstructured{}, fmt.Errorf("install Task template: %w", err)
	}
	if len(objs) != 1 {
		return unstructured.Unstructured{}, fmt.Errorf(
			"install Task template: %d documents, want 1",
			len(objs),
		)
	}
	return *objs[0], nil
}

// Objects are the stack's objects beside its templates: the install Task and,
// with a CNI, its HelmChartProxy.
func (s TinkerbellTalosStack) Objects(c StackCluster) ([]unstructured.Unstructured, error) {
	task, err := s.InstallTaskObject(c)
	if err != nil {
		return nil, err
	}
	out := []unstructured.Unstructured{task}
	cni, err := s.CNIObject(c)
	if err != nil {
		return nil, err
	}
	if cni != nil {
		out = append(out, *cni)
	}
	return out, nil
}
