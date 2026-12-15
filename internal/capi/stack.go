// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import "time"

// A stack is a supported combination of providers with typed inputs: it
// renders the ClusterClass, its variables, patches and templates, and its
// pools' worker classes, as GenerateOptions the generator renders
// (docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md §5.2).
// The types below are the pieces every stack shares.

// HealthCheck is a ClusterClass health check, for the control plane or a
// worker class: a machine is unhealthy once its node has not started within
// NodeStartupTimeout, or has been Ready Unknown or False for UnhealthyTimeout.
type HealthCheck struct {
	NodeStartupTimeout time.Duration
	UnhealthyTimeout   time.Duration
	Remediation        Remediation
}

// Remediation says whether unhealthy machines are replaced. Disabled, they
// are only reported; enabled, MaxUnhealthy stops remediation while more
// machines than that are unhealthy and MaxInFlight bounds the replacements
// under way. A nil bound is Cluster API's default.
type Remediation struct {
	Enabled      bool
	MaxUnhealthy *int64
	MaxInFlight  *int64
}

// Deletion bounds a Machine deletion: how long its node drains and how long
// its volumes take to detach before the machine goes anyway.
type Deletion struct {
	DrainTimeout        time.Duration
	VolumeDetachTimeout time.Duration
}

// AddressPool names the IPAM pool machines draw their addresses from.
type AddressPool struct {
	APIGroup string
	Kind     string
	Name     string
}

// StackCluster is the cluster a stack renders for.
type StackCluster struct {
	Name              string
	Namespace         string
	KubernetesVersion string
	Network           NetworkConfig
}

// DefaultControlPlaneHealthCheck checks control-plane machines but never
// remediates them: a replacement re-images a board whose local volumes and
// etcd member a human should decide about.
func DefaultControlPlaneHealthCheck() HealthCheck {
	return HealthCheck{
		NodeStartupTimeout: 30 * time.Minute,
		UnhealthyTimeout:   30 * time.Minute,
	}
}

// DefaultPoolHealthCheck replaces one unhealthy machine at a time, and none
// while more than one is unhealthy.
func DefaultPoolHealthCheck() HealthCheck {
	return HealthCheck{
		NodeStartupTimeout: 30 * time.Minute,
		UnhealthyTimeout:   30 * time.Minute,
		Remediation: Remediation{
			Enabled:      true,
			MaxUnhealthy: new(int64(1)),
			MaxInFlight:  new(int64(1)),
		},
	}
}

// DefaultDeletion drains for ten minutes and waits five for volumes.
func DefaultDeletion() Deletion {
	return Deletion{DrainTimeout: 10 * time.Minute, VolumeDetachTimeout: 5 * time.Minute}
}

// Render is the ClusterClass healthCheck. A disabled remediation renders
// triggerIf.unhealthyLessThanOrEqualTo 0, which short-circuits every
// remediation while the check still reports the machine.
func (h HealthCheck) Render() map[string]any {
	unhealthy := int64(h.UnhealthyTimeout / time.Second)
	out := map[string]any{
		"checks": map[string]any{
			"nodeStartupTimeoutSeconds": int64(h.NodeStartupTimeout / time.Second),
			"unhealthyNodeConditions": []any{
				map[string]any{"type": "Ready", "status": "Unknown", "timeoutSeconds": unhealthy},
				map[string]any{"type": "Ready", "status": "False", "timeoutSeconds": unhealthy},
			},
		},
	}
	remediation := map[string]any{}
	switch {
	case !h.Remediation.Enabled:
		remediation["triggerIf"] = map[string]any{"unhealthyLessThanOrEqualTo": int64(0)}
	default:
		if h.Remediation.MaxUnhealthy != nil {
			remediation["triggerIf"] = map[string]any{
				"unhealthyLessThanOrEqualTo": *h.Remediation.MaxUnhealthy,
			}
		}
		if h.Remediation.MaxInFlight != nil {
			remediation["maxInFlight"] = *h.Remediation.MaxInFlight
		}
	}
	if len(remediation) > 0 {
		out["remediation"] = remediation
	}
	return out
}

// Render is the ClusterClass deletion.
func (d Deletion) Render() map[string]any {
	return map[string]any{
		"nodeDrainTimeoutSeconds":        int64(d.DrainTimeout / time.Second),
		"nodeVolumeDetachTimeoutSeconds": int64(d.VolumeDetachTimeout / time.Second),
	}
}

// PlaceholderWorkerClass is the worker class every stack renders for the
// cluster itself. The ClusterClass webhook refuses a worker patch selector
// that matches no worker class, "*" included (proofs report §2), so the
// placeholder keeps the stack's "*" patches matched while the cluster has no
// pool. The class carries it only then: the cluster's apply leaves it out
// beside any other worker class (keepWorkerEntries), a pool's apply removes
// it (ObjectClient.RemoveWorkerEntry) and the last pool's delete puts it back
// (RenderPlaceholderClass). No topology entry uses it, so it never has a
// machine, and capi_node_pool refuses its name.
const PlaceholderWorkerClass = "capi-placeholder"

// PoolSpec is a pool's worker class: the boards it selects (a stack that
// selects boards uses Variant and AllowDiscovered) and its health check and
// machine deletion bounds.
type PoolSpec struct {
	Class           string
	Variant         string
	AllowDiscovered bool
	HealthCheck     HealthCheck
	Deletion        Deletion
}

// PoolOverrides are a pool's values for the class variables it may override
// on its topology entry; a nil or empty field is left to the class.
type PoolOverrides struct {
	TalosImage    *TalosImage
	ConfigPatches []string
}

// Stack is a supported combination of providers with typed inputs
// (design §5.2). Options renders the cluster-owned objects, the placeholder
// worker class included; WorkerClass renders one pool's worker class; and
// PoolVariables renders a pool's topology entry variable overrides.
type Stack interface {
	Options(c StackCluster, kinds *KindCatalog) (GenerateOptions, error)
	WorkerClass(c StackCluster, p PoolSpec) (WorkerClassSpec, error)
	PoolVariables(p PoolOverrides) ([]any, error)
}

// placeholderPool is the placeholder worker class's pool: boards of role
// worker and variant capi-placeholder, which no machine carries.
func placeholderPool() PoolSpec {
	return PoolSpec{
		Class:       PlaceholderWorkerClass,
		Variant:     PlaceholderWorkerClass,
		HealthCheck: DefaultPoolHealthCheck(),
		Deletion:    DefaultDeletion(),
	}
}
