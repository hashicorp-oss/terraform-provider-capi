// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// A Terraform run is one provider process that opens the same management
// cluster from every resource: with a parallelism of ten, each RPC built
// its own dynamic client, discovery client and REST mapper (two discovery
// requests) and listed every provider CRD with its OpenAPI schema (megabytes
// on a cluster with CAPT, Talos and CAAPH installed). ClientCache shares
// the clients of one connection across the process, keyed by a fingerprint
// of the rest.Config (host and every credential field, never an attribute
// value), and keeps the kind catalog, revalidated per use by a metadata-only
// list of the CRDs (name and resourceVersion): the full CRDs are read again
// only when one changed, and the entry is dropped after a clusterctl init,
// upgrade or delete. client-go's clients are safe to share; the mapper's
// memory cache is guarded.

// ClientCache shares client-go clients and kind catalogs per connection.
type ClientCache struct {
	mu      sync.Mutex
	entries map[string]*connection
}

// DefaultClientCache is the process-wide cache NewObjectClient and the
// engine's other client builders use.
var DefaultClientCache = NewClientCache()

// NewClientCache returns an empty cache.
func NewClientCache() *ClientCache {
	return &ClientCache{entries: map[string]*connection{}}
}

// connection is one cached connection: its clients and the kind catalog
// last read through it.
type connection struct {
	cfg    *rest.Config
	dyn    dynamic.Interface
	mapper *restmapper.DeferredDiscoveryRESTMapper
	// meta lists CRD metadata to revalidate the catalog; nil (a fake) means
	// the catalog is never cached.
	meta metadata.Interface
	ctrl ctrlclient.Client

	catalogMu  sync.Mutex
	catalog    *KindCatalog
	catalogRVs map[string]string
}

// RESTConfig is the cluster's rest.Config: the one it carries, else the
// one loaded from its kubeconfig file.
func (c *ClientCache) RESTConfig(cluster *Cluster) (*rest.Config, error) {
	if cluster.RESTConfig != nil {
		return cluster.RESTConfig, nil
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", cluster.KubeconfigPath)
	if err != nil {
		return nil, fmt.Errorf("loading kubeconfig of %s: %w", cluster.Name, err)
	}
	return cfg, nil
}

// connection returns the cached connection for the cluster, building its
// clients on first use.
func (c *ClientCache) connection(cluster *Cluster) (*connection, error) {
	cfg, err := c.RESTConfig(cluster)
	if err != nil {
		return nil, err
	}
	key := Fingerprint(cfg)
	c.mu.Lock()
	defer c.mu.Unlock()
	if cn, ok := c.entries[key]; ok {
		return cn, nil
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating dynamic client for %s: %w", cluster.Name, err)
	}
	disc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating discovery client for %s: %w", cluster.Name, err)
	}
	meta, err := metadata.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating metadata client for %s: %w", cluster.Name, err)
	}
	cn := &connection{
		cfg:    cfg,
		dyn:    dyn,
		mapper: restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(disc)),
		meta:   meta,
	}
	c.entries[key] = cn
	return cn, nil
}

// Dynamic is the cluster's shared dynamic client.
func (c *ClientCache) Dynamic(cluster *Cluster) (dynamic.Interface, error) {
	cn, err := c.connection(cluster)
	if err != nil {
		return nil, err
	}
	return cn.dyn, nil
}

// Controller is the cluster's shared controller-runtime client on scheme
// (built once per connection; the first scheme wins).
func (c *ClientCache) Controller(
	cluster *Cluster,
	scheme *runtime.Scheme,
) (ctrlclient.Client, error) {
	cn, err := c.connection(cluster)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cn.ctrl == nil {
		cn.ctrl, err = ctrlclient.New(cn.cfg, ctrlclient.Options{Scheme: scheme})
		if err != nil {
			return nil, fmt.Errorf("creating client for %s: %w", cluster.Name, err)
		}
	}
	return cn.ctrl, nil
}

// Invalidate drops the cluster's connection: the next use discovers the
// API and reads the CRDs again. Called after a clusterctl init, upgrade or
// delete, which change both.
func (c *ClientCache) Invalidate(cluster *Cluster) {
	cfg, err := c.RESTConfig(cluster)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, Fingerprint(cfg))
}

// Len is the number of connections cached.
func (c *ClientCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// Fingerprint identifies a connection by its host and every field that
// decides who the client is, so two clusters never share a client unless
// they are the same cluster reached as the same identity.
func Fingerprint(cfg *rest.Config) string {
	id := map[string]any{
		"host":       cfg.Host,
		"apiPath":    cfg.APIPath,
		"insecure":   cfg.Insecure,
		"serverName": cfg.ServerName,
		"caFile":     cfg.CAFile,
		"ca":         cfg.CAData,
		"certFile":   cfg.CertFile,
		"cert":       cfg.CertData,
		"keyFile":    cfg.KeyFile,
		"key":        cfg.KeyData,
		"token":      cfg.BearerToken,
		"tokenFile":  cfg.BearerTokenFile,
		"username":   cfg.Username,
		"password":   cfg.Password,
		"impersonate": map[string]any{
			"user":   cfg.Impersonate.UserName,
			"uid":    cfg.Impersonate.UID,
			"groups": cfg.Impersonate.Groups,
			"extra":  cfg.Impersonate.Extra,
		},
	}
	if cfg.AuthProvider != nil {
		id["authProvider"] = cfg.AuthProvider
	}
	if cfg.ExecProvider != nil {
		id["exec"] = map[string]any{
			"command": cfg.ExecProvider.Command,
			"args":    cfg.ExecProvider.Args,
			"env":     cfg.ExecProvider.Env,
		}
	}
	data, _ := json.Marshal(id)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// kinds is the connection's kind catalog: the cached one while the CRDs'
// resourceVersions are unchanged (one metadata-only list), else read again.
func (cn *connection) kinds(ctx context.Context, name string) (*KindCatalog, error) {
	cn.catalogMu.Lock()
	defer cn.catalogMu.Unlock()
	if cn.meta != nil && cn.catalog != nil {
		list, err := cn.meta.Resource(crdsGVR).
			List(ctx, meta_v1.ListOptions{LabelSelector: providerLabel})
		if err == nil && sameRevisions(list, cn.catalogRVs) {
			return cn.catalog, nil
		}
	}
	catalog, rvs, err := listCatalog(ctx, cn.dyn, name)
	if err != nil {
		return nil, err
	}
	if cn.meta != nil {
		cn.catalog, cn.catalogRVs = catalog, rvs
	}
	return catalog, nil
}

// sameRevisions reports whether the listed CRDs are exactly the recorded
// ones at the same resourceVersions.
func sameRevisions(list *meta_v1.PartialObjectMetadataList, recorded map[string]string) bool {
	if list == nil || len(list.Items) != len(recorded) {
		return false
	}
	for i := range list.Items {
		if rv, ok := recorded[list.Items[i].Name]; !ok || rv != list.Items[i].ResourceVersion {
			return false
		}
	}
	return true
}

// listCatalog reads the provider CRDs through a dynamic client and returns
// the catalog with each CRD's resourceVersion.
func listCatalog(
	ctx context.Context,
	dyn dynamic.Interface,
	name string,
) (*KindCatalog, map[string]string, error) {
	list, err := dyn.Resource(crdsGVR).List(ctx, meta_v1.ListOptions{LabelSelector: providerLabel})
	if err != nil {
		return nil, nil, fmt.Errorf("listing CRDs on %s: %w", name, err)
	}
	crds := make([]apiextv1.CustomResourceDefinition, 0, len(list.Items))
	rvs := make(map[string]string, len(list.Items))
	for i := range list.Items {
		var crd apiextv1.CustomResourceDefinition
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(
			list.Items[i].Object,
			&crd,
		); err != nil {
			return nil, nil, fmt.Errorf("decoding CRD %s: %w", list.Items[i].GetName(), err)
		}
		crds = append(crds, crd)
		rvs[crd.Name] = crd.ResourceVersion
	}
	return NewKindCatalog(crds), rvs, nil
}
