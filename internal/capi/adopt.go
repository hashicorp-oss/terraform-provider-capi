// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Importing an existing cluster: what a live Cluster says about the inputs
// capi_cluster would have rendered it from, and the check the first update
// after an import runs before it applies anything.

// clusterAPIGroup is the core API group.
const clusterAPIGroup = "cluster.x-k8s.io"

// LiveCluster is a Cluster as it exists on a management cluster, with the
// objects capi_cluster renders next to it in direct mode.
type LiveCluster struct {
	Cluster *unstructured.Unstructured
	// ControlPlane is the object controlPlaneRef names (direct mode).
	ControlPlane *unstructured.Unstructured
	// MachineTemplate is the control plane's machine template (direct mode,
	// when the control plane references one).
	MachineTemplate *unstructured.Unstructured
	// Class is the ClusterClass a topology Cluster instantiates, and
	// Templates the templates it references, by role.
	Class     *unstructured.Unstructured
	Templates map[string]*unstructured.Unstructured

	catalog *KindCatalog
}

// TypedRef names an object of a known group, version and kind.
type TypedRef struct {
	GVK  schema.GroupVersionKind
	Name string
}

// ClusterInputs are capi_cluster's inputs as the live cluster states them,
// in the canonical form Create would have stored. Unset fields are inputs
// the cluster cannot state (or that are absent).
type ClusterInputs struct {
	KubernetesVersion string
	Network           NetworkConfig

	// Class is set in topology mode; its namespace is the effective one
	// (the Cluster's when the reference leaves it out).
	Class *ClassRef
	// ControlPlaneReplicas is the control plane size, when set.
	ControlPlaneReplicas *int64

	// Direct mode: the clusterctl provider names of the infrastructure
	// cluster and the control plane.
	Infrastructure string
	ControlPlane   string
	// MachineSpec is the spec of the control plane's machine template when
	// the template is the cluster's own (named by the generator); otherwise
	// Template references it.
	MachineSpec map[string]any
	Template    *TypedRef

	// Topology mode, read from the ClusterClass: the class as capi_cluster
	// generates it, the cluster's topology variables, the infrastructure
	// and control-plane template specs, and every template's live name with
	// the hash the generator gives its spec.
	ClassSpec          *ClassSpec
	TopologyVariables  map[string]any
	InfrastructureSpec map[string]any
	ControlPlaneSpec   map[string]any
	Recorded           map[string]RecordedTemplate
	// Kinds are the kinds the live objects have, by kind role, for the
	// first run's RecordedKinds.
	Kinds map[string]string
}

// liveRef is a reference read from an object, in either shape: v1beta2
// {apiGroup, kind, name} or legacy {apiVersion, kind, name}.
type liveRef struct {
	GroupKind schema.GroupKind
	Name      string
}

func (r *liveRef) String() string {
	if r == nil {
		return "none"
	}
	return fmt.Sprintf("%s %s", r.GroupKind, r.Name)
}

// readRef reads the reference at path, nil when there is none.
func readRef(obj map[string]any, path ...string) *liveRef {
	m, ok, _ := unstructured.NestedMap(obj, path...)
	if !ok {
		return nil
	}
	kind, _, _ := unstructured.NestedString(m, "kind")
	name, _, _ := unstructured.NestedString(m, "name")
	if kind == "" || name == "" {
		return nil
	}
	group, _, _ := unstructured.NestedString(m, "apiGroup")
	if group == "" {
		apiVersion, _, _ := unstructured.NestedString(m, "apiVersion")
		if gv, err := schema.ParseGroupVersion(apiVersion); err == nil {
			group = gv.Group
		}
	}
	return &liveRef{GroupKind: schema.GroupKind{Group: group, Kind: kind}, Name: name}
}

func (r *liveRef) equal(o *liveRef) bool {
	if r == nil || o == nil {
		return r == o
	}
	return r.GroupKind == o.GroupKind && r.Name == o.Name
}

// machineTemplateRef reads a control plane's machine template reference:
// spec.machineTemplate.spec.infrastructureRef on the v1beta2 contract,
// spec.machineTemplate.infrastructureRef before it.
func machineTemplateRef(cp *unstructured.Unstructured) *liveRef {
	if ref := readRef(
		cp.Object,
		"spec",
		"machineTemplate",
		"spec",
		"infrastructureRef",
	); ref != nil {
		return ref
	}
	return readRef(cp.Object, "spec", "machineTemplate", "infrastructureRef")
}

// isTopology reports whether a Cluster is instantiated from a ClusterClass.
func isTopology(cluster *unstructured.Unstructured) bool {
	_, ok, _ := unstructured.NestedMap(cluster.Object, "spec", "topology")
	return ok
}

// controlPlaneTemplateBase is the name the generator gives a cluster's own
// control-plane machine template, before the hash.
func controlPlaneTemplateBase(cluster string) string { return cluster + "-control-plane" }

// ReadLiveCluster reads a Cluster and, in direct mode, its control plane and
// that control plane's machine template, at the versions the installed
// providers serve. A missing Cluster is ErrClusterNotFound; a reference to a
// kind no installed provider defines is ErrKindNotFound.
func ReadLiveCluster(
	ctx context.Context,
	client *ObjectClient,
	namespace, name string,
) (*LiveCluster, error) {
	catalog, err := client.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	return readLiveCluster(ctx, client, catalog, namespace, name)
}

// readLiveCluster is ReadLiveCluster with the provider kinds already known.
func readLiveCluster(
	ctx context.Context,
	client *ObjectClient,
	catalog *KindCatalog,
	namespace, name string,
) (*LiveCluster, error) {
	core, err := catalog.CoreVersion()
	if err != nil {
		return nil, err
	}
	clusterGVK := schema.GroupVersionKind{Group: clusterAPIGroup, Version: core, Kind: "Cluster"}
	obj, err := client.Get(ctx, clusterGVK, namespace, name)
	if errors.Is(err, ErrObjectNotFound) {
		return nil, fmt.Errorf("%w: Cluster %s/%s", ErrClusterNotFound, namespace, name)
	}
	if err != nil {
		return nil, err
	}
	live := &LiveCluster{Cluster: obj, catalog: catalog}
	if isTopology(obj) {
		if err := live.readClass(ctx, client, core); err != nil {
			return nil, err
		}
		return live, nil
	}
	cpRef := readRef(obj.Object, "spec", "controlPlaneRef")
	if cpRef == nil {
		return nil, fmt.Errorf(
			"Cluster %s/%s has neither a topology nor a controlPlaneRef; capi_cluster manages a control plane",
			namespace,
			name,
		)
	}
	_, cpGVK, err := catalog.ProviderOf(cpRef.GroupKind)
	if err != nil {
		return nil, fmt.Errorf("Cluster %s/%s controlPlaneRef: %w", namespace, name, err)
	}
	if live.ControlPlane, err = client.Get(ctx, cpGVK, namespace, cpRef.Name); err != nil {
		return nil, err
	}
	if mtRef := machineTemplateRef(live.ControlPlane); mtRef != nil {
		_, mtGVK, err := catalog.ProviderOf(mtRef.GroupKind)
		if err != nil {
			return nil, fmt.Errorf("%s %s machine template: %w", cpGVK.Kind, cpRef.Name, err)
		}
		if live.MachineTemplate, err = client.Get(ctx, mtGVK, namespace, mtRef.Name); err != nil {
			return nil, err
		}
	}
	return live, nil
}

// Inputs maps the live objects onto capi_cluster's inputs.
func (l *LiveCluster) Inputs() (*ClusterInputs, error) {
	obj := l.Cluster.Object
	in := &ClusterInputs{Network: readNetwork(obj)}
	if topology, ok, _ := unstructured.NestedMap(obj, "spec", "topology"); ok {
		in.KubernetesVersion, _, _ = unstructured.NestedString(topology, "version")
		in.Class = liveClass(l.Cluster)
		if r, ok, _ := unstructured.NestedInt64(topology, "controlPlane", "replicas"); ok {
			in.ControlPlaneReplicas = &r
		}
		if l.Class != nil {
			if err := l.classInputs(in); err != nil {
				return nil, err
			}
		}
		return in, nil
	}

	provider := func(field string) (string, error) {
		ref := readRef(obj, "spec", field)
		if ref == nil {
			return "", fmt.Errorf("Cluster %s has no %s", l.Cluster.GetName(), field)
		}
		key, _, err := l.catalog.ProviderOf(ref.GroupKind)
		if err != nil {
			return "", fmt.Errorf("Cluster %s %s: %w", l.Cluster.GetName(), field, err)
		}
		return key.Name, nil
	}
	var err error
	if in.Infrastructure, err = provider("infrastructureRef"); err != nil {
		return nil, err
	}
	if in.ControlPlane, err = provider("controlPlaneRef"); err != nil {
		return nil, err
	}
	in.Kinds = map[string]string{
		KindRoleInfrastructure: readRef(obj, "spec", "infrastructureRef").GroupKind.Kind,
		KindRoleControlPlane:   readRef(obj, "spec", "controlPlaneRef").GroupKind.Kind,
	}
	if l.ControlPlane != nil {
		in.KubernetesVersion, _, _ = unstructured.NestedString(
			l.ControlPlane.Object,
			"spec",
			"version",
		)
		if r, ok, _ := unstructured.NestedInt64(l.ControlPlane.Object, "spec", "replicas"); ok {
			in.ControlPlaneReplicas = &r
		}
	}
	if mt := l.MachineTemplate; mt != nil {
		spec, ok, _ := unstructured.NestedMap(mt.Object, "spec", "template", "spec")
		if !ok {
			spec = map[string]any{}
		}
		hash, err := specHash(map[string]any{"template": map[string]any{"spec": spec}})
		if err != nil {
			return nil, err
		}
		if mt.GetName() == controlPlaneTemplateBase(l.Cluster.GetName())+"-"+hash {
			in.MachineSpec = spec
		} else {
			in.Template = &TypedRef{GVK: mt.GroupVersionKind(), Name: mt.GetName()}
		}
	}
	return in, nil
}

// liveClass reads a topology Cluster's class with its effective namespace.
func liveClass(cluster *unstructured.Unstructured) *ClassRef {
	class := &ClassRef{Namespace: cluster.GetNamespace()}
	var ns string
	if ref, ok, _ := unstructured.NestedMap(cluster.Object, "spec", "topology", "classRef"); ok {
		class.Name, _, _ = unstructured.NestedString(ref, "name")
		ns, _, _ = unstructured.NestedString(ref, "namespace")
	} else {
		class.Name, _, _ = unstructured.NestedString(cluster.Object, "spec", "topology", "class")
		ns, _, _ = unstructured.NestedString(cluster.Object, "spec", "topology", "classNamespace")
	}
	if ns != "" {
		class.Namespace = ns
	}
	return class
}

// ReadNetwork reads a Cluster's network: spec.clusterNetwork and
// controlPlaneEndpoint.
func ReadNetwork(cluster *unstructured.Unstructured) NetworkConfig {
	return readNetwork(cluster.Object)
}

// readNetwork reads Cluster.spec.clusterNetwork and controlPlaneEndpoint.
func readNetwork(obj map[string]any) NetworkConfig {
	var net NetworkConfig
	net.PodCIDRs, _, _ = unstructured.NestedStringSlice(
		obj,
		"spec",
		"clusterNetwork",
		"pods",
		"cidrBlocks",
	)
	net.ServiceCIDRs, _, _ = unstructured.NestedStringSlice(
		obj, "spec", "clusterNetwork", "services", "cidrBlocks")
	net.ServiceDomain, _, _ = unstructured.NestedString(
		obj,
		"spec",
		"clusterNetwork",
		"serviceDomain",
	)
	if host, _, _ := unstructured.NestedString(
		obj,
		"spec",
		"controlPlaneEndpoint",
		"host",
	); host != "" {
		port, _, _ := unstructured.NestedInt64(obj, "spec", "controlPlaneEndpoint", "port")
		net.ControlPlaneEndpoint = &APIEndpoint{Host: host, Port: int32(port)}
	}
	return net
}

// CheckAdoption compares what an update would apply (rendered, from
// RenderCluster) with the live cluster, before the first update after an
// import: it refuses to re-point the Cluster at objects other than the ones
// it has, which server-side apply would otherwise do (CAPI only forbids
// removing a ref, not changing it). Every difference is reported.
func CheckAdoption(rendered []*unstructured.Unstructured, live *LiveCluster) error {
	var cluster *unstructured.Unstructured
	byKind := map[schema.GroupKind]*unstructured.Unstructured{}
	for _, obj := range rendered {
		gk := obj.GroupVersionKind().GroupKind()
		byKind[gk] = obj
		if gk == (schema.GroupKind{Group: clusterAPIGroup, Kind: "Cluster"}) {
			cluster = obj
		}
	}
	if cluster == nil {
		return errors.New("the rendered manifest has no Cluster")
	}
	name := live.Cluster.GetNamespace() + "/" + live.Cluster.GetName()
	var problems []string
	differ := func(what string, want, got fmt.Stringer) {
		problems = append(
			problems,
			fmt.Sprintf(
				"%s: the configuration renders %s, the live cluster has %s",
				what,
				want,
				got,
			),
		)
	}

	switch wantTopology, gotTopology := isTopology(cluster), isTopology(live.Cluster); {
	case wantTopology && !gotTopology:
		problems = append(
			problems,
			"the configuration sets class, but the live Cluster has no topology",
		)
	case !wantTopology && gotTopology:
		problems = append(
			problems,
			"the configuration sets infrastructure, but the live Cluster is a topology cluster (set class)",
		)
	case wantTopology:
		if want, got := liveClass(cluster), liveClass(live.Cluster); *want != *got {
			differ("spec.topology class", classString(*want), classString(*got))
		}
		if cc := byKind[schema.GroupKind{Group: clusterAPIGroup, Kind: "ClusterClass"}]; cc != nil &&
			live.Class != nil {
			for _, p := range classTemplatePaths(live.Class) {
				// A worker class the cluster does not render is a node
				// pool's (KeptWorkerEntries leaves those out): the
				// cluster's apply leaves the entry alone, since
				// machineDeployments is keyed by class, and the pool
				// checks its own.
				if p.worker != "" && !hasWorkerEntry(cc, p.worker) {
					continue
				}
				want, got := readRef(cc.Object, p.path...), readRef(live.Class.Object, p.path...)
				if p.worker != "" {
					want = workerRef(cc, p.worker, p.path...)
					got = workerRef(live.Class, p.worker, p.path...)
				}
				if !want.equal(got) {
					differ("ClusterClass "+p.where, want, got)
				}
			}
		}
	default:
		for _, field := range []string{"infrastructureRef", "controlPlaneRef"} {
			want, got := readRef(
				cluster.Object,
				"spec",
				field,
			), readRef(
				live.Cluster.Object,
				"spec",
				field,
			)
			if !want.equal(got) {
				differ("spec."+field, want, got)
			}
		}
		cpRef := readRef(cluster.Object, "spec", "controlPlaneRef")
		if cpRef != nil && live.ControlPlane != nil {
			if cp := byKind[cpRef.GroupKind]; cp != nil {
				want, got := machineTemplateRef(cp), machineTemplateRef(live.ControlPlane)
				if !want.equal(got) {
					differ("the control plane's machine template", want, got)
				}
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf(
		"the first update after importing Cluster %s would re-point it at other objects, so nothing was applied:\n- %s",
		name,
		strings.Join(problems, "\n- "),
	)
}

type classString ClassRef

func (c classString) String() string { return c.Namespace + "/" + c.Name }

// ManagesItself reports whether a Cluster holds its own Cluster object: the
// management cluster the client reaches and the one the Cluster's
// kubeconfig Secret reaches have the same kube-system namespace (UID). Both
// reads go by the fixed core resource, without discovery on either cluster,
// so a workload endpoint the caller cannot reach costs no more than ctx
// allows (capi_cluster probes this on every refresh).
func ManagesItself(
	ctx context.Context,
	client *ObjectClient,
	namespace, name string,
) (bool, error) {
	workload, cleanup, err := client.WorkloadClient(ctx, namespace, name, "")
	if err != nil {
		return false, err
	}
	defer cleanup()
	mgmt, err := client.getCore(ctx, namespacesGVR, "", "kube-system")
	if err != nil {
		return false, err
	}
	own, err := workload.getCore(ctx, namespacesGVR, "", "kube-system")
	if err != nil {
		return false, err
	}
	return mgmt.GetUID() != "" && mgmt.GetUID() == own.GetUID(), nil
}
