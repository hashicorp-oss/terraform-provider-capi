// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// InstallerKind is what installs and upgrades a management cluster's
// providers: clusterctl (the default) or Cluster API Operator.
type InstallerKind string

const (
	// InstallerClusterctl runs clusterctl init, upgrade apply and delete.
	InstallerClusterctl InstallerKind = "clusterctl"
	// InstallerOperator applies Cluster API Operator provider objects
	// (operator.cluster.x-k8s.io/v1alpha2) and lets the operator install.
	InstallerOperator InstallerKind = "operator"
)

// operatorGroupVersion is the Cluster API Operator API the installer writes.
var operatorGroupVersion = schema.GroupVersion{
	Group:   "operator.cluster.x-k8s.io",
	Version: "v1alpha2",
}

// operatorReadyTimeout bounds how long the installer waits for each
// provider object the operator reconciles.
const operatorReadyTimeout = 10 * time.Minute

// operatorPollInterval is how often a wait reads the provider objects.
const operatorPollInterval = 5 * time.Second

// OperatorKind is the Cluster API Operator kind of a provider type.
func OperatorKind(t ProviderType) string {
	switch t {
	case ProviderTypeCore:
		return "CoreProvider"
	case ProviderTypeBootstrap:
		return "BootstrapProvider"
	case ProviderTypeControlPlane:
		return "ControlPlaneProvider"
	case ProviderTypeInfrastructure:
		return "InfrastructureProvider"
	case ProviderTypeIPAM:
		return "IPAMProvider"
	case ProviderTypeAddon:
		return "AddonProvider"
	}
	return ""
}

// operatorGVK is the provider object kind of a provider type.
func operatorGVK(t ProviderType) schema.GroupVersionKind {
	return operatorGroupVersion.WithKind(OperatorKind(t))
}

// OperatorNamespace is the namespace a provider's operator object and
// components live in: the entry's namespace, else the Cluster API Operator
// chart's convention, capi-system for the core provider and
// <name>-<type>-system for the others (talos-bootstrap-system,
// helm-addon-system).
func OperatorNamespace(p ProviderConfig) string {
	if p.Namespace != "" {
		return p.Namespace
	}
	if p.Type == ProviderTypeCore {
		return "capi-system"
	}
	return fmt.Sprintf("%s-%s-system", p.Name, p.Type)
}

// operatorCRD is the CRD whose presence says Cluster API Operator is
// installed.
const operatorCRD = "coreproviders.operator.cluster.x-k8s.io"

var gvkCRD = schema.GroupVersionKind{
	Group:   "apiextensions.k8s.io",
	Version: "v1",
	Kind:    "CustomResourceDefinition",
}

var (
	gvkNamespace = schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}
	gvkSecret    = schema.GroupVersionKind{Version: "v1", Kind: "Secret"}
	gvkConfigMap = schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}
)

// ErrOperatorNotInstalled is returned when a cluster serves no Cluster API
// Operator provider kinds.
var ErrOperatorNotInstalled = errors.New("cluster API Operator is not installed")

// OperatorInstaller manages providers through Cluster API Operator: each
// configured provider is one provider object the installer applies with
// server-side apply, and the operator installs, upgrades and deletes its
// components. The operator itself is a prerequisite.
type OperatorInstaller struct {
	// open connects to a cluster; replaced in tests.
	open func(cluster *Cluster) (*ObjectClient, error)
	// defaultURL is clusterctl's built-in components URL of a provider, for
	// a fetch config that names only an owner or repository; "" when
	// clusterctl does not know it. Replaced in tests.
	defaultURL func(ctx context.Context, p ProviderConfig) string
	timeout    time.Duration
	poll       time.Duration
}

// NewOperatorInstaller creates an installer that applies provider objects
// under the provider's default field manager.
func NewOperatorInstaller() *OperatorInstaller {
	return &OperatorInstaller{
		open: func(cluster *Cluster) (*ObjectClient, error) {
			return NewObjectClient(cluster, DefaultFieldManager)
		},
		defaultURL: clusterctlDefaultURL,
		timeout:    operatorReadyTimeout,
		poll:       operatorPollInterval,
	}
}

// clusterctlDefaultURL is clusterctl's built-in URL of p, "" when unknown.
func clusterctlDefaultURL(ctx context.Context, p ProviderConfig) string {
	client, _, err := newProviderConfigClient(ctx, "", ProviderSet{})
	if err != nil {
		return ""
	}
	if def, _ := lookupDefaultProvider(client, p); def != nil {
		return def.URL()
	}
	return ""
}

// Init applies every configured provider's object and waits until the
// operator reports each installed at its version. An entry without a
// version keeps the version its object already names, as clusterctl init
// keeps an installed provider. NoDefaults has no meaning here: the
// operator installs only what is listed. A cluster that runs no core
// provider and lists none is an error, since nothing else becomes ready
// without it.
func (o *OperatorInstaller) Init(ctx context.Context, cluster *Cluster, opts InitOptions) error {
	fail := func(err error) error {
		return &CAPIError{
			Operation: "init",
			Cluster:   cluster.Name,
			Err:       fmt.Errorf("%w: %w", ErrCAPIInit, err),
		}
	}
	client, err := o.client(ctx, cluster)
	if err != nil {
		return fail(err)
	}
	if len(opts.Providers[ProviderTypeCore]) == 0 {
		cores, err := client.ListAllNamespaces(ctx, operatorGVK(ProviderTypeCore), "")
		if err != nil {
			return fail(err)
		}
		if len(cores) == 0 {
			return fail(fmt.Errorf(
				"no core provider: list one (providers.core) or create a CoreProvider on %s",
				cluster.Name,
			))
		}
	}
	applied, err := o.apply(ctx, client, opts.Providers.All())
	if err != nil {
		return fail(err)
	}
	if err := o.waitReady(ctx, client, applied); err != nil {
		return fail(err)
	}
	return nil
}

// Upgrade applies the objects of the target providers, taking their
// settings from opts.Providers, and waits until the operator reports each
// at its version. The operator re-renders a provider whose object changed.
func (o *OperatorInstaller) Upgrade(
	ctx context.Context,
	cluster *Cluster,
	opts UpgradeOptions,
) error {
	fail := func(err error) error {
		return &CAPIError{
			Operation: "upgrade",
			Cluster:   cluster.Name,
			Err:       fmt.Errorf("%w: %w", ErrCAPIUpgrade, err),
		}
	}
	targets := make([]ProviderConfig, 0, len(opts.Targets))
	for _, key := range opts.Targets {
		p, ok := providerByKey(opts.Providers, key)
		if !ok {
			return fail(fmt.Errorf("%s provider %q is not configured", key.Type, key.Name))
		}
		targets = append(targets, p)
	}
	if len(targets) == 0 {
		return nil
	}
	client, err := o.client(ctx, cluster)
	if err != nil {
		return fail(err)
	}
	applied, err := o.apply(ctx, client, targets)
	if err != nil {
		return fail(err)
	}
	if err := o.waitReady(ctx, client, applied); err != nil {
		return fail(err)
	}
	return nil
}

// Uninstall deletes the provider objects of opts.Providers (every provider
// object with All), found by kind and name in any namespace, and waits until
// they are gone: the operator removes each provider's components. A
// provider with no object is skipped.
func (o *OperatorInstaller) Uninstall(
	ctx context.Context,
	cluster *Cluster,
	opts UninstallOptions,
) error {
	fail := func(err error) error {
		return &CAPIError{
			Operation: "delete",
			Cluster:   cluster.Name,
			Err:       fmt.Errorf("%w: %w", ErrCAPIUninstall, err),
		}
	}
	client, err := o.client(ctx, cluster)
	if err != nil {
		return fail(err)
	}
	var doomed []unstructured.Unstructured
	for _, t := range AllProviderTypes() {
		items, err := client.ListAllNamespaces(ctx, operatorGVK(t), "")
		if err != nil {
			return fail(err)
		}
		for _, item := range items {
			if opts.All || slices.ContainsFunc(opts.Providers[t], func(p ProviderConfig) bool {
				return strings.EqualFold(p.Name, item.GetName())
			}) {
				doomed = append(doomed, item)
			}
		}
	}
	// Reverse install order: the core provider goes last.
	slices.Reverse(doomed)
	for _, obj := range doomed {
		if err := client.Delete(
			ctx,
			obj.GroupVersionKind(),
			obj.GetNamespace(),
			obj.GetName(),
		); err != nil {
			return fail(err)
		}
	}
	for _, obj := range doomed {
		if err := client.WaitForDeletion(
			ctx,
			obj.GroupVersionKind(),
			obj.GetNamespace(),
			obj.GetName(),
			WaitOptions{Timeout: o.timeout, PollInterval: o.poll},
		); err != nil {
			return fail(err)
		}
	}
	return nil
}

// Installed lists the cluster's provider objects: the version each runs
// (status.installedVersion, else spec.version while the first install is
// under way) and its namespace.
func (o *OperatorInstaller) Installed(
	ctx context.Context,
	cluster *Cluster,
) ([]InstalledProvider, error) {
	client, err := o.client(ctx, cluster)
	if err != nil {
		return nil, err
	}
	var out []InstalledProvider
	for _, t := range AllProviderTypes() {
		items, err := client.ListAllNamespaces(ctx, operatorGVK(t), "")
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			version, _, _ := unstructured.NestedString(item.Object, "status", "installedVersion")
			if version == "" {
				version, _, _ = unstructured.NestedString(item.Object, "spec", "version")
			}
			out = append(out, InstalledProvider{
				Name:      item.GetName(),
				Type:      t,
				Version:   version,
				Namespace: item.GetNamespace(),
			})
		}
	}
	return out, nil
}

// client opens the cluster and checks that it runs Cluster API Operator.
func (o *OperatorInstaller) client(ctx context.Context, cluster *Cluster) (*ObjectClient, error) {
	client, err := o.open(cluster)
	if err != nil {
		return nil, err
	}
	if _, err := client.Get(ctx, gvkCRD, "", operatorCRD); err != nil {
		if errors.Is(err, ErrObjectNotFound) {
			return nil, fmt.Errorf(
				"%w on %s (no CRD %s): install it before setting providers.installer = %q",
				ErrOperatorNotInstalled,
				cluster.Name,
				operatorCRD,
				InstallerOperator,
			)
		}
		return nil, err
	}
	return client, nil
}

// appliedProvider is a provider object as applied, and whether the apply
// changed its spec: only then is there a generation the operator has still
// to observe.
type appliedProvider struct {
	obj     unstructured.Unstructured
	changed bool
}

// apply writes each provider's namespace, variables Secret, additional
// manifests ConfigMap and provider object, in install order, and returns
// the provider objects as applied.
func (o *OperatorInstaller) apply(
	ctx context.Context,
	client *ObjectClient,
	providers []ProviderConfig,
) ([]appliedProvider, error) {
	slices.SortStableFunc(providers, func(a, b ProviderConfig) int {
		return slices.Index(AllProviderTypes(), a.Type) - slices.Index(AllProviderTypes(), b.Type)
	})
	var applied []appliedProvider
	for _, p := range providers {
		before, err := client.Get(ctx, operatorGVK(p.Type), OperatorNamespace(p), p.Name)
		if err != nil && !errors.Is(err, ErrObjectNotFound) {
			return nil, err
		}
		if p.Version == "" && before != nil {
			p.Version, _, _ = unstructured.NestedString(before.Object, "spec", "version")
		}
		objs, err := OperatorObjects(p, o.defaultURL(ctx, p))
		if err != nil {
			return nil, err
		}
		for i := range objs {
			live, err := client.Apply(ctx, &objs[i], true)
			if err != nil {
				return nil, err
			}
			if objs[i].GroupVersionKind() == operatorGVK(p.Type) {
				applied = append(applied, appliedProvider{
					obj:     *live,
					changed: before == nil || live.GetGeneration() != before.GetGeneration(),
				})
			}
		}
	}
	return applied, nil
}

// waitReady polls each provider object until its Ready condition is True,
// status.installedVersion is the version the object names (when it names
// one) and, when the apply changed its spec, the operator has observed that
// generation. An object the apply left as it was is not held to its
// observedGeneration: the operator only writes it after an install or
// upgrade, so a provider it has not touched since its spec last changed
// (the core provider an operator chart created, say) reports an older one
// for good. A timeout names what each unfinished object reports.
func (o *OperatorInstaller) waitReady(
	ctx context.Context,
	client *ObjectClient,
	objs []appliedProvider,
) error {
	deadline := WaitDeadline(ctx, o.timeout)
	pending := slices.Clone(objs)
	for {
		var still []appliedProvider
		var why []string
		for _, a := range pending {
			obj := a.obj
			live, err := client.Get(ctx, obj.GroupVersionKind(), obj.GetNamespace(), obj.GetName())
			if err != nil && !errors.Is(err, ErrObjectNotFound) {
				return err
			}
			if live == nil {
				live = &obj
			}
			if done, reason := operatorProviderReady(live, a.changed); !done {
				still = append(still, a)
				why = append(why, fmt.Sprintf("%s %s: %s",
					obj.GetKind(), ObjectKey(obj.GetNamespace(), obj.GetName()), reason))
			}
		}
		if len(still) == 0 {
			return nil
		}
		pending = still
		if time.Now().After(deadline) {
			return MarkTimedOut(fmt.Errorf(
				"%w: providers not installed within %v: %s",
				ErrClusterNotReady,
				o.timeout,
				strings.Join(why, "; "),
			))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(PollDelay(o.poll, deadline)):
		}
	}
}

// operatorProviderReady reports whether the operator has finished a
// provider object, and otherwise everything it has not done yet. observe
// holds it to its generation too (see waitReady).
func operatorProviderReady(obj *unstructured.Unstructured, observe bool) (bool, string) {
	var missing []string
	observed, _, _ := unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	if observe && observed < obj.GetGeneration() {
		missing = append(missing, fmt.Sprintf(
			"generation %d not yet observed (at %d)", obj.GetGeneration(), observed))
	}
	want, _, _ := unstructured.NestedString(obj.Object, "spec", "version")
	have, _, _ := unstructured.NestedString(obj.Object, "status", "installedVersion")
	if want != "" && have != want {
		missing = append(missing, fmt.Sprintf("installed %q, want %q", have, want))
	}
	if !allTrue(obj, []string{"Ready"}) {
		missing = append(missing, ConditionSummary(obj, []string{"Ready"}))
	}
	return len(missing) == 0, strings.Join(missing, ", ")
}

// providerByKey finds a configured provider by type and name.
func providerByKey(set ProviderSet, key ProviderKey) (ProviderConfig, bool) {
	for _, p := range set[key.Type] {
		if strings.EqualFold(p.Name, key.Name) {
			return p, true
		}
	}
	return ProviderConfig{}, false
}

// operatorVariablesSecret and operatorManifestsConfigMap name the objects
// a provider object refers to for its variables and additional manifests.
func operatorVariablesSecret(p ProviderConfig) string {
	return fmt.Sprintf("%s-%s-variables", p.Name, p.Type)
}

func operatorManifestsConfigMap(p ProviderConfig) string {
	return fmt.Sprintf("%s-%s-additional-manifests", p.Name, p.Type)
}

// OperatorObjects renders what installs p through Cluster API Operator, in
// apply order: its Namespace, the Secret of its variables and the ConfigMap
// of its additional manifests when it has them, and its provider object.
// defaultURL is clusterctl's built-in components URL for p, used only when
// its fetch config names an owner or repository.
//
// The provider object's spec carries what the entry sets and nothing else,
// so a field the entry leaves out keeps the operator's default:
//
//   - version, fetchConfig (url or oci verbatim; owner and repository
//     resolved to the GitHub releases URL clusterctl would use; no fetch
//     config leaves the operator's built-in registry to find it);
//   - manager (profilerAddress, maxConcurrentReconciles, verbosity,
//     featureGates, additionalArgs) and deployment (replicas, nodeSelector,
//     serviceAccountName, containers);
//   - configSecret, the Secret of config_variables and
//     secret_config_variables; additionalManifests, the ConfigMap whose
//     `manifests` key holds additional_manifests;
//   - manifestPatches and patches.
//
// resource_config renders the cluster's own objects, not the provider's.
func OperatorObjects(p ProviderConfig, defaultURL string) ([]unstructured.Unstructured, error) {
	kind := OperatorKind(p.Type)
	if kind == "" {
		return nil, fmt.Errorf(
			"provider %q: type %q has no Cluster API Operator kind",
			p.Name,
			p.Type,
		)
	}
	ns := OperatorNamespace(p)
	var out []unstructured.Unstructured

	namespace := unstructured.Unstructured{Object: map[string]any{}}
	namespace.SetGroupVersionKind(gvkNamespace)
	namespace.SetName(ns)
	out = append(out, namespace)

	spec := map[string]any{}
	if p.Version != "" {
		spec["version"] = p.Version
	}
	if fc := p.FetchConfig; fc != nil {
		switch {
		case fc.URL != "":
			spec["fetchConfig"] = map[string]any{"url": fc.URL}
		case fc.OCI != "":
			spec["fetchConfig"] = map[string]any{"oci": fc.OCI}
		case fc.Owner != "" || fc.Repository != "":
			u, err := ResolveFetchURL(p, defaultURL)
			if err != nil {
				return nil, err
			}
			spec["fetchConfig"] = map[string]any{"url": u}
		}
	}
	if m := operatorManager(p.Manager); len(m) > 0 {
		spec["manager"] = m
	}
	if d := operatorDeployment(p.Deployment); len(d) > 0 {
		spec["deployment"] = d
	}
	if len(p.ConfigVariables) > 0 || len(p.SecretConfigVariables) > 0 {
		data := map[string]any{}
		for _, vars := range []map[string]string{p.ConfigVariables, p.SecretConfigVariables} {
			for k, v := range vars {
				data[k] = base64.StdEncoding.EncodeToString([]byte(v))
			}
		}
		secret := unstructured.Unstructured{Object: map[string]any{"type": "Opaque", "data": data}}
		secret.SetGroupVersionKind(gvkSecret)
		secret.SetNamespace(ns)
		secret.SetName(operatorVariablesSecret(p))
		out = append(out, secret)
		spec["configSecret"] = map[string]any{"name": secret.GetName(), "namespace": ns}
	}
	if p.AdditionalManifests != "" {
		cm := unstructured.Unstructured{Object: map[string]any{
			"data": map[string]any{"manifests": p.AdditionalManifests},
		}}
		cm.SetGroupVersionKind(gvkConfigMap)
		cm.SetNamespace(ns)
		cm.SetName(operatorManifestsConfigMap(p))
		out = append(out, cm)
		spec["additionalManifests"] = map[string]any{"name": cm.GetName(), "namespace": ns}
	}
	if len(p.ManifestPatches) > 0 {
		patches := make([]any, 0, len(p.ManifestPatches))
		for _, mp := range p.ManifestPatches {
			patches = append(patches, mp)
		}
		spec["manifestPatches"] = patches
	}
	if len(p.Patches) > 0 {
		patches := make([]any, 0, len(p.Patches))
		for _, pc := range p.Patches {
			entry := map[string]any{"patch": pc.Patch}
			if t := pc.Target; t != nil {
				target := map[string]any{}
				setIf(target, "group", t.Group)
				setIf(target, "version", t.Version)
				setIf(target, "kind", t.Kind)
				setIf(target, "name", t.Name)
				setIf(target, "namespace", t.Namespace)
				setIf(target, "labelSelector", t.LabelSelector)
				entry["target"] = target
			}
			patches = append(patches, entry)
		}
		spec["patches"] = patches
	}

	provider := unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	provider.SetGroupVersionKind(operatorGVK(p.Type))
	provider.SetNamespace(ns)
	provider.SetName(p.Name)
	out = append(out, provider)
	return out, nil
}

// operatorManager renders spec.manager.
func operatorManager(m *ManagerConfig) map[string]any {
	out := map[string]any{}
	if m == nil {
		return out
	}
	setIf(out, "profilerAddress", m.ProfilerAddress)
	if m.MaxConcurrentReconciles != nil {
		out["maxConcurrentReconciles"] = *m.MaxConcurrentReconciles
	}
	if m.Verbosity != nil {
		out["verbosity"] = *m.Verbosity
	}
	if len(m.FeatureGates) > 0 {
		gates := map[string]any{}
		for _, k := range slices.Sorted(maps.Keys(m.FeatureGates)) {
			gates[k] = m.FeatureGates[k]
		}
		out["featureGates"] = gates
	}
	if len(m.AdditionalArgs) > 0 {
		args := map[string]any{}
		for k, v := range m.AdditionalArgs {
			args[k] = v
		}
		out["additionalArgs"] = args
	}
	return out
}

// operatorDeployment renders spec.deployment.
func operatorDeployment(d *DeploymentConfig) map[string]any {
	out := map[string]any{}
	if d == nil {
		return out
	}
	if d.Replicas != nil {
		out["replicas"] = *d.Replicas
	}
	if len(d.NodeSelector) > 0 {
		sel := map[string]any{}
		for k, v := range d.NodeSelector {
			sel[k] = v
		}
		out["nodeSelector"] = sel
	}
	setIf(out, "serviceAccountName", d.ServiceAccountName)
	if len(d.Containers) > 0 {
		containers := make([]any, 0, len(d.Containers))
		for _, c := range d.Containers {
			entry := map[string]any{"name": c.Name}
			setIf(entry, "imageUrl", c.ImageURL)
			if len(c.Args) > 0 {
				args := map[string]any{}
				for k, v := range c.Args {
					args[k] = v
				}
				entry["args"] = args
			}
			if len(c.Command) > 0 {
				cmd := make([]any, 0, len(c.Command))
				for _, s := range c.Command {
					cmd = append(cmd, s)
				}
				entry["command"] = cmd
			}
			containers = append(containers, entry)
		}
		out["containers"] = containers
	}
	return out
}

func setIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}
