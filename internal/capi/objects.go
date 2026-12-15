// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

// ErrObjectNotFound is returned when an object, or the CRD that would serve
// it, does not exist.
var ErrObjectNotFound = errors.New("object not found")

// DefaultFieldManager is the server-side-apply field manager the provider's
// object resources use.
const DefaultFieldManager = "terraform-provider-capi"

// ObjectClient is the server-side-apply engine behind every per-object
// resource: apply under a field manager, get, list, delete, patch, wait for
// conditions or for deletion, and the kind catalog of the cluster.
type ObjectClient struct {
	cluster      *Cluster
	dyn          dynamic.Interface
	mapper       meta.RESTMapper
	resetMapper  func()
	fieldManager string
	// takeOver, when set, makes every apply take the fields it owns over
	// from other field managers (WithTakeOver).
	takeOver *TakeOverReport
	// kinds, when set, serves Catalog instead of the cluster's CRDs
	// (WithKindResolver).
	kinds KindResolver
	// conn, when set, is the shared connection whose catalog Catalog
	// returns (revalidated per call).
	conn *connection
	// workloads, when set, serves WorkloadClient instead of a connection
	// through the cluster's kubeconfig Secret (WithWorkloadClients).
	workloads WorkloadClientFunc
}

// WorkloadClientFunc opens a client on a workload cluster by namespace and
// name; the cleanup is never nil.
type WorkloadClientFunc func(
	ctx context.Context,
	namespace, cluster, fieldManager string,
) (*ObjectClient, func(), error)

// WithWorkloadClients returns a client sharing this one's connection whose
// WorkloadClient opens workload clusters through f: how a test serves a
// workload cluster from a fake.
func (c *ObjectClient) WithWorkloadClients(f WorkloadClientFunc) *ObjectClient {
	cp := *c
	cp.workloads = f
	return &cp
}

// NewObjectClient connects to a cluster's API with client-go, sharing the
// connection's clients and kind catalog with every other client of the
// same connection in the process (DefaultClientCache).
func NewObjectClient(cluster *Cluster, fieldManager string) (*ObjectClient, error) {
	cn, err := DefaultClientCache.connection(cluster)
	if err != nil {
		return nil, err
	}
	client := NewObjectClientFor(cluster, cn.dyn, cn.mapper, cn.mapper.Reset, fieldManager)
	client.conn = cn
	return client, nil
}

// NewObjectClientFor builds an ObjectClient on an existing dynamic client and
// REST mapper; reset, when set, invalidates the mapper's discovery cache so a
// CRD installed since the last call is found.
func NewObjectClientFor(
	cluster *Cluster,
	dyn dynamic.Interface,
	mapper meta.RESTMapper,
	reset func(),
	fieldManager string,
) *ObjectClient {
	if fieldManager == "" {
		fieldManager = DefaultFieldManager
	}
	return &ObjectClient{
		cluster:      cluster,
		dyn:          dyn,
		mapper:       mapper,
		resetMapper:  reset,
		fieldManager: fieldManager,
	}
}

// WithFieldManager returns a client sharing this one's connection that
// applies under another field manager, so a resource can own its part of an
// object (one topology entry of a Cluster) independently of the rest.
func (c *ObjectClient) WithFieldManager(fieldManager string) *ObjectClient {
	if fieldManager == "" {
		fieldManager = DefaultFieldManager
	}
	cp := *c
	cp.fieldManager = fieldManager
	return &cp
}

// Cluster is the cluster the client talks to.
func (c *ObjectClient) Cluster() *Cluster { return c.cluster }

// FieldManager is the server-side-apply manager name.
func (c *ObjectClient) FieldManager() string { return c.fieldManager }

// resource resolves a kind to its REST resource, namespaced when the kind
// is. A kind the mapper does not know is retried once after a discovery
// reset, then reported as ErrObjectNotFound: no CRD, no objects.
func (c *ObjectClient) resource(
	gvk schema.GroupVersionKind,
	namespace string,
) (dynamic.ResourceInterface, error) {
	mapping, err := c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if c.retryMapping(err) {
		mapping, err = c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	}
	if err != nil {
		if meta.IsNoMatchError(err) {
			return nil, fmt.Errorf(
				"%w: no resource serves %s on %s",
				ErrObjectNotFound,
				gvk,
				c.cluster.Name,
			)
		}
		return nil, fmt.Errorf("resolving %s on %s: %w", gvk, c.cluster.Name, err)
	}
	if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
		if namespace == "" {
			namespace = "default"
		}
		return c.dyn.Resource(mapping.Resource).Namespace(namespace), nil
	}
	return c.dyn.Resource(mapping.Resource), nil
}

// retryMapping resets the mapper's discovery cache and reports that a
// mapping should be tried again, only when the mapper found no match (a
// CRD installed since the cache was filled). A transport error is not cured
// by a discovery reset and would only double every connection failure.
func (c *ObjectClient) retryMapping(err error) bool {
	if err == nil || c.resetMapper == nil || !meta.IsNoMatchError(err) {
		return false
	}
	c.resetMapper()
	return true
}

// Core kinds read by their fixed resources (getCore).
var (
	namespacesGVR = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	secretsGVR    = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
)

// getCore reads one object of a built-in kind by its fixed resource (core
// v1 Namespaces, Secrets), namespaced when namespace is set, without the
// REST mapper: no discovery round trip, so the read is bounded by ctx
// alone. A missing object is ErrObjectNotFound.
func (c *ObjectClient) getCore(
	ctx context.Context,
	gvr schema.GroupVersionResource,
	namespace, name string,
) (*unstructured.Unstructured, error) {
	var res dynamic.ResourceInterface = c.dyn.Resource(gvr)
	if namespace != "" {
		res = c.dyn.Resource(gvr).Namespace(namespace)
	}
	obj, err := res.Get(ctx, name, meta_v1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf(
			"%w: %s %s",
			ErrObjectNotFound,
			gvr.Resource,
			ObjectKey(namespace, name),
		)
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s %s: %w", gvr.Resource, ObjectKey(namespace, name), err)
	}
	return obj, nil
}

// storageMigrationManagers name the updates a provider's upgrade makes to
// rewrite every stored object at a new API version (Tinkerbell v0.29 moves
// Hardware, Templates and Workflows to v1alpha2 under
// "tinkerbell-storage-migration"). Such a manager owns every field it
// rewrote without meaning to keep any value, so it is no claim against an
// apply.
var storageMigrationManagers = map[string]bool{"tinkerbell-storage-migration": true}

// conflictForceable reports whether err is a server-side-apply conflict an
// apply may force past: every conflicting manager is a storage migration's
// update on the object itself, or, when takingOver, another tool's apply on
// the object itself. The API server names an apply's manager as a bare
// quoted name and appends the subresource, or "using <version>" (and a
// time) for an update, to any other; this provider's own managers are
// never forced past.
func conflictForceable(err error, takingOver bool) bool {
	var status *apierrors.StatusError
	if !apierrors.IsConflict(err) || !errors.As(err, &status) || status.ErrStatus.Details == nil {
		return false
	}
	found := false
	for _, cause := range status.ErrStatus.Details.Causes {
		if cause.Type != meta_v1.CauseTypeFieldManagerConflict {
			return false
		}
		rest := strings.TrimPrefix(cause.Message, "conflict with ")
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return false
		}
		manager, err := strconv.Unquote(quoted)
		if err != nil || manager == "" || ownManager(manager) {
			return false
		}
		tail := rest[len(quoted):]
		switch {
		case tail == "" && takingOver:
		case strings.HasPrefix(tail, " using ") && storageMigrationManagers[manager]:
		default:
			return false
		}
		found = true
	}
	return found
}

// conflictManagers names the field managers a server-side-apply conflict
// reports (" (kubectl, capt-controller)"), read from the status causes the
// API server attaches; "" when the error carries none.
func conflictManagers(err error) string {
	var status *apierrors.StatusError
	if !errors.As(err, &status) || status.ErrStatus.Details == nil {
		return ""
	}
	var managers []string
	seen := map[string]bool{}
	for _, cause := range status.ErrStatus.Details.Causes {
		if cause.Type != meta_v1.CauseTypeFieldManagerConflict {
			continue
		}
		manager := strings.TrimPrefix(cause.Message, "conflict with ")
		if manager == "" || seen[manager] {
			continue
		}
		seen[manager] = true
		managers = append(managers, manager)
	}
	if len(managers) == 0 {
		return ""
	}
	return " (" + strings.Join(managers, ", ") + ")"
}

// Apply server-side-applies obj under the client's field manager and
// returns the live object. force takes ownership of fields another manager
// holds; without it a conflict is an error naming that manager.
func (c *ObjectClient) Apply(
	ctx context.Context,
	obj *unstructured.Unstructured,
	force bool,
) (*unstructured.Unstructured, error) {
	gvk := obj.GroupVersionKind()
	res, err := c.resource(gvk, obj.GetNamespace())
	if err != nil {
		return nil, err
	}
	// status is a subresource and never part of an apply.
	toApply := obj.DeepCopy()
	delete(toApply.Object, "status")
	data, err := json.Marshal(toApply.Object)
	if err != nil {
		return nil, fmt.Errorf("encoding %s %s: %w", gvk.Kind, obj.GetName(), err)
	}
	patch := func(force bool) (*unstructured.Unstructured, error) {
		return res.Patch(
			ctx,
			obj.GetName(),
			k8stypes.ApplyPatchType,
			data,
			meta_v1.PatchOptions{FieldManager: c.fieldManager, Force: &force},
		)
	}
	live, err := patch(force)
	// A storage migration's ownership is no claim; and taking over (the
	// first apply after an import) includes a field whose value this apply
	// changes, which the manager that applied it before would otherwise
	// refuse. Only from those managers: a controller's update or one of this
	// provider's own managers still conflicts.
	if err != nil && !force && conflictForceable(err, c.takeOver != nil) {
		live, err = patch(true)
	}
	if err != nil {
		if apierrors.IsConflict(err) {
			return nil, fmt.Errorf(
				"applying %s %s/%s: the object is owned by another field manager%s; take it over or set the resource's force option where it has one: %w",
				gvk.Kind,
				obj.GetNamespace(),
				obj.GetName(),
				conflictManagers(err),
				err,
			)
		}
		return nil, fmt.Errorf(
			"applying %s %s/%s: %w",
			gvk.Kind,
			obj.GetNamespace(),
			obj.GetName(),
			err,
		)
	}
	if c.takeOver != nil {
		written, taken, skipped, err := c.takeOverLive(ctx, res, live)
		if err != nil {
			return nil, err
		}
		c.takeOver.add(gvk, obj.GetNamespace(), obj.GetName(), taken, skipped)
		live = written
	}
	return live, nil
}

// Get reads one object. A missing object or kind returns ErrObjectNotFound.
func (c *ObjectClient) Get(
	ctx context.Context,
	gvk schema.GroupVersionKind,
	namespace, name string,
) (*unstructured.Unstructured, error) {
	res, err := c.resource(gvk, namespace)
	if err != nil {
		return nil, err
	}
	obj, err := res.Get(ctx, name, meta_v1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: %s %s/%s", ErrObjectNotFound, gvk.Kind, namespace, name)
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s %s/%s: %w", gvk.Kind, namespace, name, err)
	}
	return obj, nil
}

// GetByGroupKind reads one object of a kind in the version the API server
// prefers: what a v1beta2 reference (apiGroup, kind, name) can reach without
// the CRD catalog.
func (c *ObjectClient) GetByGroupKind(
	ctx context.Context,
	gk schema.GroupKind,
	namespace, name string,
) (*unstructured.Unstructured, error) {
	mapping, err := c.mapper.RESTMapping(gk)
	if c.retryMapping(err) {
		mapping, err = c.mapper.RESTMapping(gk)
	}
	if err != nil {
		if meta.IsNoMatchError(err) {
			return nil, fmt.Errorf(
				"%w: no resource serves %s on %s",
				ErrObjectNotFound,
				gk,
				c.cluster.Name,
			)
		}
		return nil, fmt.Errorf("resolving %s on %s: %w", gk, c.cluster.Name, err)
	}
	return c.Get(ctx, mapping.GroupVersionKind, namespace, name)
}

// List lists objects of a kind in a namespace (every namespace when empty
// for namespaced kinds is not supported; pass the namespace). A missing
// kind lists nothing.
func (c *ObjectClient) List(
	ctx context.Context,
	gvk schema.GroupVersionKind,
	namespace, labelSelector string,
) ([]unstructured.Unstructured, error) {
	res, err := c.resource(gvk, namespace)
	if errors.Is(err, ErrObjectNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	list, err := res.List(ctx, meta_v1.ListOptions{LabelSelector: labelSelector})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("listing %s in %s: %w", gvk.Kind, namespace, err)
	}
	return list.Items, nil
}

// ListAllNamespaces lists objects of a kind across every namespace (a
// cluster-scoped kind lists as List does). A missing kind lists nothing.
func (c *ObjectClient) ListAllNamespaces(
	ctx context.Context,
	gvk schema.GroupVersionKind,
	labelSelector string,
) ([]unstructured.Unstructured, error) {
	mapping, err := c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if c.retryMapping(err) {
		mapping, err = c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	}
	if err != nil {
		if meta.IsNoMatchError(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("resolving %s on %s: %w", gvk, c.cluster.Name, err)
	}
	list, err := c.dyn.Resource(mapping.Resource).List(
		ctx, meta_v1.ListOptions{LabelSelector: labelSelector})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("listing %s: %w", gvk.Kind, err)
	}
	return list.Items, nil
}

// Delete deletes one object with foreground propagation. A missing object
// or kind is not an error.
func (c *ObjectClient) Delete(
	ctx context.Context,
	gvk schema.GroupVersionKind,
	namespace, name string,
) error {
	res, err := c.resource(gvk, namespace)
	if errors.Is(err, ErrObjectNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// Background: the owning controller orders what follows (see
	// DynamicApplier.Delete).
	policy := meta_v1.DeletePropagationBackground
	err = res.Delete(ctx, name, meta_v1.DeleteOptions{PropagationPolicy: &policy})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting %s %s/%s: %w", gvk.Kind, namespace, name, err)
	}
	return nil
}

// Patch applies a patch of the given type.
func (c *ObjectClient) Patch(
	ctx context.Context,
	gvk schema.GroupVersionKind,
	namespace, name string,
	pt k8stypes.PatchType,
	data []byte,
) (*unstructured.Unstructured, error) {
	res, err := c.resource(gvk, namespace)
	if err != nil {
		return nil, err
	}
	obj, err := res.Patch(ctx, name, pt, data, meta_v1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: %s %s/%s", ErrObjectNotFound, gvk.Kind, namespace, name)
	}
	if err != nil {
		return nil, fmt.Errorf("patching %s %s/%s: %w", gvk.Kind, namespace, name, err)
	}
	return obj, nil
}

// WaitForConditions polls until every named condition is True. A timeout
// reports each condition's current state and message, which is where a
// controller explains itself, and is marked ErrWaitTimeout. The wait, and on
// a timeout each named condition that is not True, go to the context's
// Operation.
func (c *ObjectClient) WaitForConditions(
	ctx context.Context,
	gvk schema.GroupVersionKind,
	namespace, name string,
	conditions []string,
	opts WaitOptions,
) (err error) {
	if len(conditions) == 0 {
		return nil
	}
	op := OperationFrom(ctx)
	target := gvk.Kind + " " + ObjectKey(namespace, name)
	wait := op.StartWait(target, conditions...)
	defer func() { wait.Done(err) }()
	_, timeout, poll := waitDefaults(namespace, opts)
	deadline := WaitDeadline(ctx, timeout)
	var last *unstructured.Unstructured
	for {
		obj, err := c.Get(ctx, gvk, namespace, name)
		if err != nil && !errors.Is(err, ErrObjectNotFound) {
			return err
		}
		if obj != nil {
			last = obj
			if allTrue(obj, conditions) {
				return nil
			}
		}
		if time.Now().After(deadline) {
			op.FailingConditions(target, last, conditions)
			return MarkTimedOut(fmt.Errorf(
				"%w: %s %s/%s did not reach %v within %v: %s",
				ErrClusterNotReady,
				gvk.Kind,
				namespace,
				name,
				conditions,
				timeout,
				ConditionSummary(last, conditions),
			))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(PollDelay(poll, deadline)):
		}
	}
}

// WaitForDeletion polls until the object is gone. A timeout is marked
// ErrWaitTimeout and names the object's finalizers.
func (c *ObjectClient) WaitForDeletion(
	ctx context.Context,
	gvk schema.GroupVersionKind,
	namespace, name string,
	opts WaitOptions,
) error {
	_, timeout, poll := waitDefaults(namespace, opts)
	deadline := WaitDeadline(ctx, timeout)
	for {
		obj, err := c.Get(ctx, gvk, namespace, name)
		if errors.Is(err, ErrObjectNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return MarkTimedOut(fmt.Errorf(
				"%w: %s %s/%s still exists after %v (finalizers: %v)",
				ErrClusterNotDeleted,
				gvk.Kind,
				namespace,
				name,
				timeout,
				obj.GetFinalizers(),
			))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(PollDelay(poll, deadline)):
		}
	}
}

// WithKindResolver returns a client sharing this one's connection whose
// Catalog comes from r instead of the cluster's CRDs, so a test can serve a
// fixed catalog (or count the lookups).
func (c *ObjectClient) WithKindResolver(r KindResolver) *ObjectClient {
	cp := *c
	cp.kinds = r
	return &cp
}

// Catalog lists the provider CRDs installed on the cluster, through the
// client's own connection: no second kubeconfig parse or clientset. Every
// call lists them again (no cache survives the client, which lives for one
// operation, and capi_cluster installs CRDs mid-apply), so a caller that
// needs the catalog more than once keeps it.
func (c *ObjectClient) Catalog(ctx context.Context) (*KindCatalog, error) {
	if c.kinds != nil {
		return c.kinds.Kinds(ctx, c.cluster)
	}
	if c.conn != nil {
		return c.conn.kinds(ctx, c.cluster.Name)
	}
	catalog, _, err := listCatalog(ctx, c.dyn, c.cluster.Name)
	return catalog, err
}

func allTrue(obj *unstructured.Unstructured, conditions []string) bool {
	for _, cond := range conditions {
		if !hasCondition(obj, cond, "True") {
			return false
		}
	}
	return true
}

// ConditionSummary renders the state of the named conditions on obj, with
// reason and message, for diagnostics.
func ConditionSummary(obj *unstructured.Unstructured, conditions []string) string {
	if obj == nil {
		return "object not found"
	}
	raw, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	byType := map[string]map[string]any{}
	for _, c := range raw {
		if m, ok := c.(map[string]any); ok {
			typ, _, _ := unstructured.NestedString(m, "type")
			byType[typ] = m
		}
	}
	var parts []string
	for _, want := range conditions {
		m, ok := byType[want]
		if !ok {
			parts = append(parts, want+"=absent")
			continue
		}
		status, _, _ := unstructured.NestedString(m, "status")
		reason, _, _ := unstructured.NestedString(m, "reason")
		message, _, _ := unstructured.NestedString(m, "message")
		s := want + "=" + status
		if reason != "" {
			s += " (" + reason + ")"
		}
		if message != "" {
			s += ": " + message
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}
