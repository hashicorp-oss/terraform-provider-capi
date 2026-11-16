// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func boolp(b bool) *bool { return &b }

func TestAddonResources_Schema(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		res      resource.Resource
		typeName string
		attrs    []string
	}{
		{NewHelmChartProxyResource(), "capi_helm_chart_proxy", []string{"cluster", "cluster_selector", "chart", "release", "strategy", "options", "credentials", "tls", "wait", "force_delete", "status", "conditions"}},
		{NewClusterResourceSetResource(), "capi_cluster_resource_set", []string{"cluster", "cluster_selector", "strategy", "manifests", "secrets", "prune", "wait", "objects", "status", "conditions"}},
	} {
		resp := &resource.SchemaResponse{}
		tc.res.Schema(ctx, resource.SchemaRequest{}, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("%s: %v", tc.typeName, resp.Diagnostics)
		}
		for _, a := range tc.attrs {
			if _, ok := resp.Schema.Attributes[a]; !ok {
				t.Errorf("%s: missing attribute %s", tc.typeName, a)
			}
		}
		meta := &resource.MetadataResponse{}
		tc.res.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "capi"}, meta)
		if meta.TypeName != tc.typeName {
			t.Errorf("type name = %s", meta.TypeName)
		}
	}
}

func helmInputs() helmChartProxyInputs {
	return helmChartProxyInputs{
		Name:             "cilium",
		Namespace:        "capi",
		APIVersion:       "addons.cluster.x-k8s.io/v1alpha1",
		ClusterSelector:  map[string]string{clusterNameLabel: "prod"},
		ChartName:        "cilium",
		RepoURL:          "oci://quay.io/cilium/charts",
		Version:          "1.18.2",
		ReleaseName:      "cilium",
		ReleaseNamespace: "kube-system",
		Values:           "kubeProxyReplacement: true\n",
		Strategy:         "Continuous",
		Options: helmOptions{
			Wait:     boolp(true),
			Timeout:  dur(10 * time.Minute),
			SkipCRDs: boolp(false),
			CreateNamespace: boolp(
				true,
			),
			Force:                boolp(true),
			MaxHistory:           i64(3),
			KeepHistory:          boolp(false),
			UninstallDescription: "bye",
		},
		CredentialsName: "quay-creds",
		CASecret:        "repo-ca",
		InsecureSkipTLS: boolp(false),
	}
}

func TestRenderHelmChartProxy(t *testing.T) {
	in := helmInputs()
	obj := renderHelmChartProxy(in)
	if obj.GetAPIVersion() != "addons.cluster.x-k8s.io/v1alpha1" ||
		obj.GetKind() != "HelmChartProxy" ||
		obj.GetNamespace() != "capi" ||
		obj.GetName() != "cilium" {
		t.Errorf(
			"identity = %s %s %s/%s",
			obj.GetAPIVersion(),
			obj.GetKind(),
			obj.GetNamespace(),
			obj.GetName(),
		)
	}
	spec := nestedMap(t, obj.Object, "spec")
	if nestedMap(t, spec, "clusterSelector", "matchLabels")[clusterNameLabel] != "prod" ||
		spec["chartName"] != "cilium" ||
		spec["repoURL"] != "oci://quay.io/cilium/charts" ||
		spec["version"] != "1.18.2" {
		t.Errorf("spec = %v", spec)
	}
	if spec["releaseName"] != "cilium" || spec["namespace"] != "kube-system" ||
		spec["valuesTemplate"] != "kubeProxyReplacement: true\n" ||
		spec["reconcileStrategy"] != "Continuous" {
		t.Errorf("release = %v", spec)
	}
	opts := nestedMap(t, spec, "options")
	if opts["wait"] != true || opts["timeout"] != "10m0s" || opts["skipCRDs"] != false {
		t.Errorf("options = %v", opts)
	}
	if _, ok := opts["atomic"]; ok {
		t.Error("unset options are not rendered")
	}
	if nestedMap(t, opts, "install")["createNamespace"] != true ||
		nestedMap(t, opts, "upgrade")["force"] != true ||
		nestedMap(t, opts, "upgrade")["maxHistory"] != int64(3) {
		t.Errorf("nested options = %v", opts)
	}
	if nestedMap(t, opts, "uninstall")["keepHistory"] != false ||
		nestedMap(t, opts, "uninstall")["description"] != "bye" {
		t.Errorf("uninstall = %v", opts["uninstall"])
	}
	creds := nestedMap(t, spec, "credentials")
	if nestedMap(t, creds, "secret")["name"] != "quay-creds" ||
		nestedMap(t, creds, "secret")["namespace"] != "capi" ||
		creds["key"] != "config.json" {
		t.Errorf("credentials = %v", creds)
	}
	tls := nestedMap(t, spec, "tlsConfig")
	if nestedMap(t, tls, "caSecret")["name"] != "repo-ca" || tls["insecureSkipTLSVerify"] != false {
		t.Errorf("tls = %v", tls)
	}

	back := readLiveHelmChartProxy(obj)
	if back.ChartName != in.ChartName || back.RepoURL != in.RepoURL || back.Version != in.Version ||
		back.ReleaseName != in.ReleaseName ||
		back.ReleaseNamespace != in.ReleaseNamespace ||
		back.Values != in.Values ||
		back.Strategy != "Continuous" {
		t.Errorf("read back = %+v", back)
	}
	if back.ClusterSelector[clusterNameLabel] != "prod" || back.CredentialsName != "quay-creds" ||
		back.CredentialsKey != "config.json" ||
		back.CASecret != "repo-ca" ||
		back.InsecureSkipTLS == nil ||
		*back.InsecureSkipTLS {
		t.Errorf("read back = %+v", back)
	}
	o := back.Options
	if o.Wait == nil || !*o.Wait || o.Atomic != nil || o.Timeout == nil ||
		*o.Timeout != 10*time.Minute ||
		o.CreateNamespace == nil ||
		o.Force == nil ||
		o.MaxHistory == nil ||
		*o.MaxHistory != 3 ||
		o.KeepHistory == nil ||
		o.UninstallDescription != "bye" {
		t.Errorf("read back options = %+v", o)
	}

	// Minimal: nothing optional rendered, the strategy defaulted.
	minimal := helmChartProxyInputs{
		Name:            "x",
		Namespace:       "capi",
		APIVersion:      in.APIVersion,
		ClusterSelector: map[string]string{"tier": "edge"},
		ChartName:       "c",
		RepoURL:         "https://r",
	}
	spec = nestedMap(t, renderHelmChartProxy(minimal).Object, "spec")
	for _, absent := range []string{"version", "releaseName", "namespace", "valuesTemplate", "options", "credentials", "tlsConfig"} {
		if _, ok := spec[absent]; ok {
			t.Errorf("%s rendered without a value", absent)
		}
	}
	if spec["reconcileStrategy"] != "Continuous" {
		t.Error("strategy defaults to Continuous")
	}
}

func TestHelmChartProxyInputs_Validate(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*helmChartProxyInputs)
		want   string
	}{
		"ok":          {func(*helmChartProxyInputs) {}, ""},
		"no selector": {func(in *helmChartProxyInputs) { in.ClusterSelector = nil }, "one of cluster or cluster_selector"},
		"no chart":    {func(in *helmChartProxyInputs) { in.ChartName = "" }, "chart.name and chart.repository"},
		"bad repo":    {func(in *helmChartProxyInputs) { in.RepoURL = "quay.io/x" }, "must start with"},
		"bad strategy": {func(in *helmChartProxyInputs) {
			in.Strategy = "Sometimes"
		}, "not Continuous or InstallOnce"},
	} {
		t.Run(name, func(t *testing.T) {
			in := helmInputs()
			tc.mutate(&in)
			err := in.validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

func helmProxyObject(
	generation, observed int64,
	matching []string,
	conds []map[string]any,
) *unstructured.Unstructured {
	obj := renderHelmChartProxy(helmInputs())
	obj.SetGeneration(generation)
	clusters := make([]any, 0, len(matching))
	for _, c := range matching {
		clusters = append(clusters, map[string]any{"kind": "Cluster", "name": c})
	}
	raw := make([]any, 0, len(conds))
	for _, c := range conds {
		raw = append(raw, c)
	}
	obj.Object["status"] = map[string]any{
		"observedGeneration": observed,
		"matchingClusters":   clusters,
		"conditions":         raw,
	}
	return obj
}

func releaseObject(
	cluster, status string,
	revision, generation, observed int64,
	ready bool,
	message string,
) *unstructured.Unstructured {
	obj := newObject(
		gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmReleaseProxy"),
		"capi",
		"cilium-"+cluster,
		map[string]string{helmChartProxyLabel: "cilium"},
		nil,
	)
	obj.SetGeneration(generation)
	obj.Object["spec"] = map[string]any{"clusterRef": map[string]any{"name": cluster}}
	readyStatus := "False"
	if ready {
		readyStatus = "True"
	}
	obj.Object["status"] = map[string]any{
		"status":             status,
		"revision":           revision,
		"observedGeneration": observed,
		"conditions": []any{
			map[string]any{
				"type":    helmReleaseReady,
				"status":  readyStatus,
				"reason":  "HelmInstallOrUpgradeFailed",
				"message": message,
			},
		},
	}
	return obj
}

func TestHelmChartProxyReady(t *testing.T) {
	trueConds := []map[string]any{
		{"type": helmReleaseProxySpecsUpToDate, "status": "True"},
		{"type": helmReleaseProxiesReady, "status": "True"},
	}
	// Stale generation: not ready whatever the conditions say.
	if ready, why := helmChartProxyReady(
		helmProxyObject(2, 1, nil, trueConds),
		nil,
		helmChartProxyWaitDefaults,
	); ready ||
		!strings.Contains(why, "current generation") {
		t.Errorf("stale = %v %q", ready, why)
	}
	// Vacuously ready with no matching clusters.
	if ready, _ := helmChartProxyReady(
		helmProxyObject(2, 2, nil, trueConds),
		nil,
		helmChartProxyWaitDefaults,
	); !ready {
		t.Error("no clusters, conditions True: ready")
	}
	// A matched cluster without a release yet.
	if ready, why := helmChartProxyReady(
		helmProxyObject(2, 2, []string{"prod"}, trueConds),
		nil,
		helmChartProxyWaitDefaults,
	); ready ||
		!strings.Contains(why, "no HelmReleaseProxy for prod") {
		t.Errorf("missing release = %v %q", ready, why)
	}
	failed := readHelmRelease(
		releaseObject(
			"prod",
			"failed",
			2,
			1,
			1,
			false,
			"Error: timed out waiting for the condition",
		),
	)
	if ready, why := helmChartProxyReady(
		helmProxyObject(2, 2, []string{"prod"}, trueConds),
		[]helmRelease{failed},
		helmChartProxyWaitDefaults,
	); ready ||
		!strings.Contains(why, "prod: failed (revision 2): Error: timed out") {
		t.Errorf("failed release = %v %q", ready, why)
	}
	// A release the release controller has not caught up on.
	stale := readHelmRelease(releaseObject("prod", "deployed", 2, 3, 2, true, ""))
	if ready, _ := helmChartProxyReady(
		helmProxyObject(2, 2, []string{"prod"}, trueConds),
		[]helmRelease{stale},
		helmChartProxyWaitDefaults,
	); ready {
		t.Error("a release at a stale generation is not ready")
	}
	good := readHelmRelease(releaseObject("prod", "deployed", 2, 3, 3, true, ""))
	if ready, why := helmChartProxyReady(
		helmProxyObject(2, 2, []string{"prod"}, trueConds),
		[]helmRelease{good},
		helmChartProxyWaitDefaults,
	); !ready {
		t.Errorf("ready release = %v %q", ready, why)
	}
	if good.String() != "prod: deployed (revision 2)" {
		t.Errorf("String = %q", good.String())
	}
	// A False condition names itself.
	falseConds := []map[string]any{
		{"type": helmReleaseProxySpecsUpToDate, "status": "True"},
		{
			"type":    helmReleaseProxiesReady,
			"status":  "False",
			"reason":  "HelmInstallOrUpgradeFailed",
			"message": "1 of 1 completed",
		},
	}
	if ready, why := helmChartProxyReady(
		helmProxyObject(2, 2, []string{"prod"}, falseConds),
		[]helmRelease{good},
		helmChartProxyWaitDefaults,
	); ready ||
		!strings.Contains(why, "HelmReleaseProxiesReady=False") {
		t.Errorf("false condition = %v %q", ready, why)
	}
	// No conditions requested: only the releases matter.
	if ready, _ := helmChartProxyReady(
		helmProxyObject(2, 2, []string{"prod"}, nil),
		[]helmRelease{good},
		nil,
	); !ready {
		t.Error("no conditions, good release: ready")
	}
	if names := matchingClusterNames(
		helmProxyObject(1, 1, []string{"b", "a"}, nil),
	); strings.Join(
		names,
		",",
	) != "a,b" {
		t.Errorf("matching = %v", names)
	}
}

const crsManifests = `apiVersion: v1
kind: Namespace
metadata:
  name: gateway-system
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: gateway
  namespace: gateway-system
spec:
  replicas: 2
---
`

func helmChartProxySchema(t *testing.T) schema.Schema {
	t.Helper()
	resp := resource.SchemaResponse{}
	NewHelmChartProxyResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp.Schema
}

// testCRD is a provider CRD with one served, stored version.
func testCRD(
	name, group, kind, plural, provider, version string,
) apiextv1.CustomResourceDefinition {
	return apiextv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{"cluster.x-k8s.io/provider": provider},
		},
		Spec: apiextv1.CustomResourceDefinitionSpec{
			Group: group,
			Names: apiextv1.CustomResourceDefinitionNames{Kind: kind, Plural: plural},
			Scope: apiextv1.NamespaceScoped,
			Versions: []apiextv1.CustomResourceDefinitionVersion{
				{Name: version, Served: true, Storage: true},
			},
		},
	}
}

// caaphCatalog is a catalog of the core Cluster and the CAAPH kinds.
func caaphCatalog() *capi.KindCatalog {
	const addons = "addons.cluster.x-k8s.io"
	return capi.NewKindCatalog([]apiextv1.CustomResourceDefinition{
		testCRD(
			"clusters.cluster.x-k8s.io",
			"cluster.x-k8s.io",
			"Cluster",
			"clusters",
			"cluster-api",
			"v1beta2",
		),
		testCRD(
			"helmchartproxies."+addons,
			addons,
			"HelmChartProxy",
			"helmchartproxies",
			"addon-helm",
			"v1alpha1",
		),
		testCRD(
			"helmreleaseproxies."+addons,
			addons,
			"HelmReleaseProxy",
			"helmreleaseproxies",
			"addon-helm",
			"v1alpha1",
		),
	})
}

// stubHelmChartProxyClient serves the resource's connection from client.
func stubHelmChartProxyClient(t *testing.T, client *capi.ObjectClient) {
	t.Helper()
	prev := openObjectClient
	openObjectClient = func(context.Context, types.Object) (*capi.ObjectClient, func(), diag.Diagnostics) {
		return client, func() {}, nil
	}
	t.Cleanup(func() { openObjectClient = prev })
}

// A refresh finds the canonical options.timeout ("10m0s"): the state keeps
// the configured spelling ("10m") when it is the same duration, and reports
// a different one as drift.
func TestHelmChartProxyResource_ReadKeepsTheConfiguredDurationSpelling(t *testing.T) {
	ctx := context.Background()
	proxyGVK := gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmChartProxy")
	releaseGVK := gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmReleaseProxy")
	client, _ := fakeObjectClient(t, proxyGVK, releaseGVK)
	client = client.WithKindResolver(&countingResolver{catalog: caaphCatalog()})
	stubHelmChartProxyClient(t, client)
	live := renderHelmChartProxy(helmChartProxyInputs{
		Name:            "cilium",
		Namespace:       "capi",
		APIVersion:      "addons.cluster.x-k8s.io/v1alpha1",
		ClusterSelector: map[string]string{clusterNameLabel: "prod"},
		ChartName:       "cilium",
		RepoURL:         "oci://quay.io/cilium/charts",
		Version:         "1.18.2",
		Strategy:        "Continuous",
		Options:         helmOptions{Timeout: dur(10 * time.Minute)},
	})
	if _, err := client.Apply(ctx, live, false); err != nil {
		t.Fatal(err)
	}
	s := helmChartProxySchema(t)
	options := func(timeout string) types.Object {
		return mustObject(t, ctx, helmOptionsAttrTypes(), helmOptionsModel{
			Timeout:   durationValueOf(timeout),
			Install:   types.ObjectNull(helmInstallOptionsAttrTypes()),
			Upgrade:   types.ObjectNull(helmUpgradeOptionsAttrTypes()),
			Uninstall: types.ObjectNull(helmUninstallOptionsAttrTypes()),
		})
	}
	prior := helmChartProxyResourceModel{
		ID:              types.StringValue("capi/cilium"),
		Name:            types.StringValue("cilium"),
		Namespace:       types.StringValue("capi"),
		Cluster:         clusterRefValue(t, "prod", "capi", nullConnection()),
		ClusterSelector: types.MapNull(types.StringType),
		Chart: mustObject(t, ctx, helmChartAttrTypes(), helmChartModel{
			Name:       types.StringValue("cilium"),
			Repository: types.StringValue("oci://quay.io/cilium/charts"),
			Version:    types.StringValue("1.18.2"),
		}),
		Release:       types.ObjectNull(helmChartReleaseAttrTypes()),
		Strategy:      types.StringValue("Continuous"),
		Options:       options("10m"),
		Credentials:   types.ObjectNull(helmCredentialsAttrTypes()),
		TLS:           types.ObjectNull(helmTLSAttrTypes()),
		Wait:          types.ObjectNull(objectWaitAttrTypes()),
		ForceDelete:   types.BoolValue(false),
		Manifest:      types.StringValue("x"),
		Status:        types.ObjectNull(helmChartProxyStatusAttrTypes()),
		Conditions:    types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
		LastOperation: lastOperationNull(),
		Timeouts:      timeoutsNullValue(),
	}
	timeoutOf := func(st tfsdk.State) string {
		t.Helper()
		var got helmChartProxyResourceModel
		if d := st.Get(ctx, &got); d.HasError() {
			t.Fatal(d)
		}
		var o helmOptionsModel
		if d := got.Options.As(ctx, &o, basetypes.ObjectAsOptions{}); d.HasError() {
			t.Fatal(d)
		}
		return o.Timeout.ValueString()
	}

	// What the read itself finds is the canonical spelling...
	canonical := prior
	if d := (&helmChartProxyResource{}).setFromLive(
		ctx,
		&canonical,
		readLiveHelmChartProxy(live),
	); d.HasError() {
		t.Fatal(d)
	}
	if got := timeoutOf(tfsdk.State{Schema: s, Raw: modelRaw(t, s, &canonical)}); got != "10m0s" {
		t.Fatalf("live options.timeout = %q, want the canonical 10m0s", got)
	}

	// ...and the framework keeps the configured one, being the same duration.
	state := readThroughServer(t, "capi_helm_chart_proxy", s, modelRaw(t, s, &prior))
	if got := timeoutOf(state); got != "10m" {
		t.Errorf("options.timeout = %q after a refresh, want the configured 10m", got)
	}

	// A different duration is drift, reported as the object has it.
	drifted := prior
	drifted.Options = options("5m")
	state = readThroughServer(t, "capi_helm_chart_proxy", s, modelRaw(t, s, &drifted))
	if got := timeoutOf(state); got != "10m0s" {
		t.Errorf("options.timeout = %q after a refresh, want the live 10m0s", got)
	}
}

// Deleting a proxy whose releases are orphaned resolves the catalog once:
// the Cluster lookup uses the catalog the kinds came from.
func TestHelmChartProxyResource_OrphanedReleasesReuseTheCatalog(t *testing.T) {
	ctx := context.Background()
	proxyGVK := gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmChartProxy")
	releaseGVK := gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmReleaseProxy")
	clusterGVK := gvkFor("cluster.x-k8s.io/v1beta2", "Cluster")
	client, _ := fakeObjectClient(t, proxyGVK, releaseGVK, clusterGVK)
	resolver := &countingResolver{catalog: caaphCatalog()}
	client = client.WithKindResolver(resolver)
	release := newObject(releaseGVK, "capi", "cilium-gone", map[string]string{
		helmChartProxyLabel: "cilium",
	}, nil)
	release.Object["spec"] = map[string]any{"clusterRef": map[string]any{"name": "gone"}}
	if _, err := client.Apply(ctx, release, false); err != nil {
		t.Fatal(err)
	}
	r := &helmChartProxyResource{}
	kinds, err := r.kinds(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	if kinds.proxy != proxyGVK || kinds.release != releaseGVK {
		t.Errorf("kinds = %+v", kinds)
	}
	orphans, err := r.orphanedReleases(ctx, client, kinds, "capi", "cilium")
	if err != nil {
		t.Fatal(err)
	}
	if len(orphans) != 1 || orphans[0].GetName() != "cilium-gone" {
		t.Errorf("orphans = %v, want cilium-gone", orphanNames(orphans))
	}
	if resolver.calls != 1 {
		t.Errorf("the CRDs were listed %d times, want once per operation", resolver.calls)
	}
}

// An import records the options the object sets: the configuration that
// repeats them plans no `options` change, and a proxy that sets none
// imports the block null.
func TestHelmChartProxyResource_ImportReadsOptions(t *testing.T) {
	ctx := context.Background()
	proxyGVK := gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmChartProxy")
	releaseGVK := gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmReleaseProxy")
	client, _ := fakeObjectClient(t, proxyGVK, releaseGVK)
	client = client.WithKindResolver(&countingResolver{catalog: caaphCatalog()})
	stubObjectClient(t, client)
	yes, no := true, false
	proxy := func(name string, o helmOptions) {
		t.Helper()
		if _, err := client.Apply(ctx, renderHelmChartProxy(helmChartProxyInputs{
			Name:            name,
			Namespace:       "capi",
			APIVersion:      "addons.cluster.x-k8s.io/v1alpha1",
			ClusterSelector: map[string]string{clusterNameLabel: "prod"},
			ChartName:       name,
			RepoURL:         "oci://quay.io/cilium/charts",
			Strategy:        "Continuous",
			Options:         o,
		}), false); err != nil {
			t.Fatal(err)
		}
	}
	proxy("cilium", helmOptions{
		Wait:                 &yes,
		Atomic:               &no,
		Timeout:              dur(5 * time.Minute),
		CreateNamespace:      &yes,
		CleanupOnFail:        &yes,
		UninstallDescription: "removed by terraform",
	})
	proxy("plain", helmOptions{})

	s := helmChartProxySchema(t)
	imported := func(id string) helmChartProxyResourceModel {
		t.Helper()
		server, err := providerserver.NewProtocol6WithError(New("test")())()
		if err != nil {
			t.Fatal(err)
		}
		resp, err := server.ImportResourceState(
			ctx,
			&tfprotov6.ImportResourceStateRequest{TypeName: "capi_helm_chart_proxy", ID: id},
		)
		if err != nil {
			t.Fatal(err)
		}
		if hasError(resp.Diagnostics) || len(resp.ImportedResources) != 1 {
			t.Fatalf("import %s: %v", id, resp.Diagnostics)
		}
		raw, err := resp.ImportedResources[0].State.Unmarshal(s.Type().TerraformType(ctx))
		if err != nil {
			t.Fatal(err)
		}
		var got helmChartProxyResourceModel
		if d := (tfsdk.State{Schema: s, Raw: raw}).Get(ctx, &got); d.HasError() {
			t.Fatal(d)
		}
		return got
	}

	var o helmOptionsModel
	if d := imported("capi/cilium").Options.As(ctx, &o, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if !o.Wait.ValueBool() || o.Atomic.IsNull() || o.Atomic.ValueBool() {
		t.Errorf("wait = %s, atomic = %s, want true and an explicit false", o.Wait, o.Atomic)
	}
	if !o.WaitForJobs.IsNull() {
		t.Errorf("wait_for_jobs = %s, want null: the object does not set it", o.WaitForJobs)
	}
	if got := o.Timeout.ValueString(); got != "5m0s" {
		t.Errorf("timeout = %q, want 5m0s", got)
	}
	var install helmInstallOptionsModel
	if d := o.Install.As(ctx, &install, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if !install.CreateNamespace.ValueBool() || !install.IncludeCRDs.IsNull() {
		t.Errorf("install = %s", o.Install)
	}
	var upgrade helmUpgradeOptionsModel
	if d := o.Upgrade.As(ctx, &upgrade, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if !upgrade.CleanupOnFail.ValueBool() || !upgrade.MaxHistory.IsNull() {
		t.Errorf("upgrade = %s", o.Upgrade)
	}
	var uninstall helmUninstallOptionsModel
	if d := o.Uninstall.As(ctx, &uninstall, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if uninstall.Description.ValueString() != "removed by terraform" ||
		!uninstall.KeepHistory.IsNull() {
		t.Errorf("uninstall = %s", o.Uninstall)
	}

	if plain := imported("capi/plain"); !plain.Options.IsNull() {
		t.Errorf("options = %s, want null for a proxy that sets none", plain.Options)
	}
}

// An import records the `cluster` reference: the namespace and connection
// always, and the name from the selector's cluster-name label (alone or
// next to other labels) or, without one, from the single cluster the
// controller reports as matched. cluster_selector keeps a selector that is
// more than the name label.
func TestHelmChartProxyResource_ImportReadsCluster(t *testing.T) {
	ctx := context.Background()
	proxyGVK := gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmChartProxy")
	releaseGVK := gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmReleaseProxy")
	client, fake := fakeObjectClient(t, proxyGVK, releaseGVK)
	client = client.WithKindResolver(&countingResolver{catalog: caaphCatalog()})
	stubObjectClient(t, client)
	proxies := fake.Resource(proxyGVK.GroupVersion().WithResource("helmchartproxys")).
		Namespace("capi")
	proxy := func(name string, selector map[string]string, matching ...string) {
		t.Helper()
		obj := renderHelmChartProxy(helmChartProxyInputs{
			Name:            name,
			Namespace:       "capi",
			APIVersion:      "addons.cluster.x-k8s.io/v1alpha1",
			ClusterSelector: selector,
			ChartName:       name,
			RepoURL:         "oci://quay.io/cilium/charts",
			Strategy:        "Continuous",
		})
		clusters := make([]any, 0, len(matching))
		for _, m := range matching {
			clusters = append(clusters, map[string]any{"name": m, "namespace": "capi"})
		}
		applied, err := client.Apply(ctx, obj, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(clusters) == 0 {
			return
		}
		// The controller's status: an apply of the spec does not carry it.
		applied.Object["status"] = map[string]any{"matchingClusters": clusters}
		if _, err := proxies.Update(ctx, applied, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	proxy("named", map[string]string{clusterNameLabel: "prod"}, "prod")
	proxy("named-and-more", map[string]string{clusterNameLabel: "prod", "tier": "edge"})
	proxy("by-label", map[string]string{"cni": "cilium"}, "prod")
	proxy("fleet", map[string]string{"cni": "cilium-fleet"}, "prod", "staging")

	s := helmChartProxySchema(t)
	for id, want := range map[string]struct {
		cluster  string
		selector bool
	}{
		"capi/named":          {cluster: "prod"},
		"capi/named-and-more": {cluster: "prod", selector: true},
		"capi/by-label":       {cluster: "prod", selector: true},
		"capi/fleet":          {selector: true},
	} {
		server, err := providerserver.NewProtocol6WithError(New("test")())()
		if err != nil {
			t.Fatal(err)
		}
		resp, err := server.ImportResourceState(
			ctx,
			&tfprotov6.ImportResourceStateRequest{
				TypeName: "capi_helm_chart_proxy",
				ID:       id + "@mgmt",
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if hasError(resp.Diagnostics) || len(resp.ImportedResources) != 1 {
			t.Fatalf("import %s: %v", id, resp.Diagnostics)
		}
		raw, err := resp.ImportedResources[0].State.Unmarshal(s.Type().TerraformType(ctx))
		if err != nil {
			t.Fatal(err)
		}
		var got helmChartProxyResourceModel
		if d := (tfsdk.State{Schema: s, Raw: raw}).Get(ctx, &got); d.HasError() {
			t.Fatal(d)
		}
		var ref clusterRefModel
		if d := got.Cluster.As(ctx, &ref, basetypes.ObjectAsOptions{}); d.HasError() {
			t.Fatal(d)
		}
		if ref.Name.ValueString() != want.cluster || (want.cluster == "") != ref.Name.IsNull() {
			t.Errorf("%s: cluster.name = %s, want %q", id, ref.Name, want.cluster)
		}
		if ref.Namespace.ValueString() != "capi" {
			t.Errorf("%s: cluster.namespace = %s, want capi", id, ref.Namespace)
		}
		var conn connectionModel
		if d := ref.Connection.As(ctx, &conn, basetypes.ObjectAsOptions{}); d.HasError() {
			t.Fatal(d)
		}
		var kube kubernetesConfigModel
		if d := conn.Kubernetes.As(ctx, &kube, basetypes.ObjectAsOptions{}); d.HasError() {
			t.Fatal(d)
		}
		if kube.ConfigContext.ValueString() != "mgmt" || kube.ConfigPath.ValueString() == "" {
			t.Errorf("%s: cluster.connection.kubernetes = %s", id, conn.Kubernetes)
		}
		if got.ClusterSelector.IsNull() == want.selector {
			t.Errorf("%s: cluster_selector = %s", id, got.ClusterSelector)
		}
	}
}
