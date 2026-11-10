// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/tools/clientcmd"
	clusterctlv1 "sigs.k8s.io/cluster-api/cmd/clusterctl/api/v1alpha3"
)

// ErrKindNotFound reports that the management cluster holds no CRD for a
// provider kind the manifest generator needs.
var ErrKindNotFound = errors.New("no CRD found")

const (
	// providerLabel is the label clusterctl stamps on every provider object,
	// valued with clusterctl's manifest label (cluster-api, infrastructure-docker, ...).
	providerLabel = "cluster.x-k8s.io/provider"

	// contractLabelPrefix prefixes the CAPI contract labels a provider CRD
	// carries (cluster.x-k8s.io/v1beta2: v1beta1) naming the API version(s)
	// that implement a given core contract.
	contractLabelPrefix = "cluster.x-k8s.io/"

	coreClustersCRD = "clusters.cluster.x-k8s.io"
)

// crdsGVR is the CustomResourceDefinition resource, read through the dynamic
// client so no second client or discovery round trip is needed for it.
var crdsGVR = schema.GroupVersionResource{
	Group:    "apiextensions.k8s.io",
	Version:  "v1",
	Resource: "customresourcedefinitions",
}

// RefShape describes how a control-plane kind references its machine
// template, which changed with the v1beta2 contract.
type RefShape string

const (
	// RefShapeContract is spec.machineTemplate.spec.infrastructureRef {apiGroup, kind, name}.
	RefShapeContract RefShape = "contract"
	// RefShapeLegacy is spec.machineTemplate.infrastructureRef {apiVersion, kind, name, namespace}.
	RefShapeLegacy RefShape = "legacy"
)

// ManifestLabel returns the clusterctl provider label value for this provider.
func (k ProviderKey) ManifestLabel() string {
	return clusterctlv1.ManifestLabel(k.Name, k.Type.Clusterctl())
}

// KindResolver produces the CRD catalog of a management cluster.
type KindResolver interface {
	Kinds(ctx context.Context, mgmt *Cluster) (*KindCatalog, error)
}

// CRDKindResolver lists the CAPI CRDs installed on a management cluster.
type CRDKindResolver struct{}

// NewCRDKindResolver returns a resolver backed by the apiextensions API.
func NewCRDKindResolver() *CRDKindResolver { return &CRDKindResolver{} }

// Kinds implements KindResolver.
func (r *CRDKindResolver) Kinds(ctx context.Context, mgmt *Cluster) (*KindCatalog, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", mgmt.KubeconfigPath)
	if err != nil {
		return nil, fmt.Errorf("loading kubeconfig: %w", err)
	}
	cs, err := apiextclient.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating apiextensions client: %w", err)
	}
	list, err := cs.ApiextensionsV1().
		CustomResourceDefinitions().
		List(ctx, metav1.ListOptions{LabelSelector: providerLabel})
	if err != nil {
		return nil, fmt.Errorf("listing CRDs: %w", err)
	}
	return NewKindCatalog(list.Items), nil
}

// KindCatalog resolves provider kinds and API versions from the CRDs
// installed on a management cluster, so the generator never needs a
// hardcoded table of provider kinds.
type KindCatalog struct {
	crds []apiextv1.CustomResourceDefinition
	// coreVersion stands in for the core Cluster CRD's storage version when
	// the catalog was built from a single provider's release, which ships no
	// core CRD.
	coreVersion string
}

// NewKindCatalog builds a catalog from a CRD list.
func NewKindCatalog(crds []apiextv1.CustomResourceDefinition) *KindCatalog {
	return &KindCatalog{crds: crds}
}

// CoreVersion returns the storage version of the core Cluster CRD, which is
// the CAPI contract every provider is resolved against.
func (c *KindCatalog) CoreVersion() (string, error) {
	if c.coreVersion != "" {
		return c.coreVersion, nil
	}
	for _, crd := range c.crds {
		if crd.Name != coreClustersCRD {
			continue
		}
		if v := storageVersion(crd); v != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf(
		"%w: %s (is the core provider installed?)",
		ErrKindNotFound,
		coreClustersCRD,
	)
}

// Resolve returns the GVK of the provider's CRD whose kind ends in suffix
// (Cluster, ClusterTemplate, MachineTemplate, ControlPlane, ControlPlaneTemplate,
// ConfigTemplate). Among several matches the kinds named after the provider
// win (docker: DockerCluster, not the DevCluster CAPD ships next to it);
// then the shortest kind, when it is unique; otherwise the call fails naming
// every candidate. The name test is a heuristic: a provider whose kinds do
// not all carry its name (hetzner's HCloudMachineTemplate next to
// HetznerBareMetalMachineTemplate) resolves to the one that does.
func (c *KindCatalog) Resolve(p ProviderKey, suffix string) (schema.GroupVersionKind, error) {
	label := p.ManifestLabel()
	var matches []apiextv1.CustomResourceDefinition
	var seen []string
	for _, crd := range c.crds {
		if crd.Labels[providerLabel] != label {
			continue
		}
		seen = append(seen, crd.Spec.Names.Kind)
		if strings.HasSuffix(crd.Spec.Names.Kind, suffix) {
			matches = append(matches, crd)
		}
	}
	if len(matches) == 0 {
		sort.Strings(seen)
		return schema.GroupVersionKind{}, fmt.Errorf(
			"%w: kind *%s for provider %s (CRDs labelled %s=%s: %v)",
			ErrKindNotFound,
			suffix,
			label,
			providerLabel,
			label,
			seen,
		)
	}
	if named := kindsNamedAfter(p.Name, matches); len(named) > 0 {
		matches = named
	}
	sort.Slice(matches, func(i, j int) bool {
		ki, kj := matches[i].Spec.Names.Kind, matches[j].Spec.Names.Kind
		if len(ki) != len(kj) {
			return len(ki) < len(kj)
		}
		return ki < kj
	})
	if len(matches) > 1 && len(matches[0].Spec.Names.Kind) == len(matches[1].Spec.Names.Kind) {
		kinds := make([]string, 0, len(matches))
		for _, m := range matches {
			kinds = append(kinds, m.Spec.Names.Kind)
		}
		return schema.GroupVersionKind{}, fmt.Errorf(
			"kind *%s for provider %s is ambiguous: %v",
			suffix,
			label,
			kinds,
		)
	}
	crd := matches[0]
	ver, err := c.versionFor(crd)
	if err != nil {
		return schema.GroupVersionKind{}, err
	}
	return schema.GroupVersionKind{
		Group:   crd.Spec.Group,
		Version: ver,
		Kind:    crd.Spec.Names.Kind,
	}, nil
}

// ResolveAs is Resolve with an explicit kind: the CRD of the provider
// whose kind is kind when it carries suffix, else kind's family (`DevCluster`
// for suffix `MachineTemplate` is `DevMachineTemplate`), found exactly or
// not at all. An empty kind is the heuristic.
func (c *KindCatalog) ResolveAs(
	p ProviderKey,
	suffix, kind string,
) (schema.GroupVersionKind, error) {
	if kind == "" {
		return c.Resolve(p, suffix)
	}
	want := kind
	if !strings.HasSuffix(kind, suffix) {
		want = kindPrefix(kind) + suffix
	}
	label := p.ManifestLabel()
	var seen []string
	for _, crd := range c.crds {
		if crd.Labels[providerLabel] != label {
			continue
		}
		seen = append(seen, crd.Spec.Names.Kind)
		if crd.Spec.Names.Kind != want {
			continue
		}
		ver, err := c.versionFor(crd)
		if err != nil {
			return schema.GroupVersionKind{}, err
		}
		return schema.GroupVersionKind{
			Group:   crd.Spec.Group,
			Version: ver,
			Kind:    crd.Spec.Names.Kind,
		}, nil
	}
	sort.Strings(seen)
	return schema.GroupVersionKind{}, fmt.Errorf(
		"%w: kind %s (from kind %q) for provider %s (CRDs labelled %s=%s: %v)",
		ErrKindNotFound,
		want,
		kind,
		label,
		providerLabel,
		label,
		seen,
	)
}

// kindSuffixes are the object suffixes a provider's kinds share a family
// prefix before, longest first.
var kindSuffixes = []string{
	"ControlPlaneTemplate",
	"MachinePoolTemplate",
	"ClusterTemplate",
	"MachineTemplate",
	"ConfigTemplate",
	"ControlPlane",
	"MachinePool",
	"Cluster",
	"Machine",
	"Config",
}

// kindPrefix is a kind's family prefix: the kind without its object suffix
// (`DevCluster` and `DevMachineTemplate` are both `Dev`).
func kindPrefix(kind string) string {
	for _, s := range kindSuffixes {
		if strings.HasSuffix(kind, s) && len(kind) > len(s) {
			return strings.TrimSuffix(kind, s)
		}
	}
	return kind
}

// kindsNamedAfter returns the CRDs whose kind starts with the provider's
// name, both compared lowercased and without separators (in-cluster:
// InClusterIPPool).
func kindsNamedAfter(
	provider string,
	crds []apiextv1.CustomResourceDefinition,
) []apiextv1.CustomResourceDefinition {
	prefix := kindKey(provider)
	if prefix == "" {
		return nil
	}
	var out []apiextv1.CustomResourceDefinition
	for _, crd := range crds {
		if strings.HasPrefix(kindKey(crd.Spec.Names.Kind), prefix) {
			out = append(out, crd)
		}
	}
	return out
}

// kindKey lowercases s and drops the separators a provider name may carry.
func kindKey(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

// versionFor picks the API version to emit for a CRD: the served version the
// CRD's contract label names for the core contract in use (the newest when
// the label lists several), else the storage version. Core CRDs are the
// contract, so they always use their storage version.
func (c *KindCatalog) versionFor(crd apiextv1.CustomResourceDefinition) (string, error) {
	core, err := c.CoreVersion()
	if err != nil {
		return "", err
	}
	if crd.Labels[providerLabel] == clusterctlv1.ManifestLabel(
		"cluster-api",
		clusterctlv1.CoreProviderType,
	) {
		return storageVersion(crd), nil
	}
	served := map[string]bool{}
	for _, v := range crd.Spec.Versions {
		served[v.Name] = v.Served
	}
	best := ""
	for v := range strings.SplitSeq(crd.Labels[contractLabelPrefix+core], "_") {
		if v == "" || !served[v] {
			continue
		}
		if best == "" || version.CompareKubeAwareVersionStrings(v, best) > 0 {
			best = v
		}
	}
	if best != "" {
		return best, nil
	}
	if v := storageVersion(crd); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("CRD %s has no storage version", crd.Name)
}

// ControlPlaneRefShape inspects the control-plane CRD's OpenAPI schema for
// gvk to learn where and how it references its machine template.
func (c *KindCatalog) ControlPlaneRefShape(gvk schema.GroupVersionKind) (RefShape, error) {
	for _, crd := range c.crds {
		if crd.Spec.Group != gvk.Group || crd.Spec.Names.Kind != gvk.Kind {
			continue
		}
		for _, v := range crd.Spec.Versions {
			if v.Name != gvk.Version {
				continue
			}
			if v.Schema == nil || v.Schema.OpenAPIV3Schema == nil {
				return "", fmt.Errorf(
					"CRD %s version %s has no schema to inspect",
					crd.Name,
					v.Name,
				)
			}
			mt := v.Schema.OpenAPIV3Schema.Properties["spec"].Properties["machineTemplate"]
			if _, ok := mt.Properties["spec"].Properties["infrastructureRef"]; ok {
				return RefShapeContract, nil
			}
			if _, ok := mt.Properties["infrastructureRef"]; ok {
				return RefShapeLegacy, nil
			}
			return "", fmt.Errorf(
				"CRD %s version %s: no machineTemplate infrastructureRef in schema",
				crd.Name,
				v.Name,
			)
		}
		return "", fmt.Errorf("CRD %s does not serve version %s", crd.Name, gvk.Version)
	}
	return "", fmt.Errorf("%w: %s", ErrKindNotFound, gvk)
}

func storageVersion(crd apiextv1.CustomResourceDefinition) string {
	for _, v := range crd.Spec.Versions {
		if v.Storage {
			return v.Name
		}
	}
	return ""
}

// ProviderOf is the reverse of Resolve: the provider whose CRD defines the
// group and kind, and the GVK to use for it (the version Resolve would
// pick). A kind no installed provider CRD defines is ErrKindNotFound.
func (c *KindCatalog) ProviderOf(
	gk schema.GroupKind,
) (ProviderKey, schema.GroupVersionKind, error) {
	for _, crd := range c.crds {
		if crd.Spec.Group != gk.Group || crd.Spec.Names.Kind != gk.Kind {
			continue
		}
		key, ok := providerKeyFromLabel(crd.Labels[providerLabel])
		if !ok {
			return ProviderKey{}, schema.GroupVersionKind{}, fmt.Errorf(
				"CRD %s has an unrecognised %s label %q",
				crd.Name,
				providerLabel,
				crd.Labels[providerLabel],
			)
		}
		ver, err := c.versionFor(crd)
		if err != nil {
			return ProviderKey{}, schema.GroupVersionKind{}, err
		}
		return key, gk.WithVersion(ver), nil
	}
	return ProviderKey{}, schema.GroupVersionKind{}, fmt.Errorf(
		"%w: %s (no installed provider defines it)",
		ErrKindNotFound,
		gk,
	)
}
