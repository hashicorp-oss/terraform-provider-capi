// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"fmt"
	"maps"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// DefaultCiliumRepository is the chart repository a CiliumCNI without one uses.
const DefaultCiliumRepository = "https://helm.cilium.io/"

// CiliumCNI installs Cilium through a CAAPH HelmChartProxy. Values is YAML;
// its top-level keys replace the Talos requirements the stack merges under
// them.
type CiliumCNI struct {
	Version    string
	Repository string
	Values     string
}

// ciliumTalosValues are Talos' requirements, from the Talos Cilium guide and
// the values talos runs: kube-proxy replaced, the API reached through
// KubePrism because no Service routing exists before Cilium does, cgroup v2
// already mounted by Talos, and capabilities instead of SYS_MODULE, which
// Talos does not grant.
func ciliumTalosValues() map[string]any {
	return map[string]any{
		"kubeProxyReplacement": true,
		"k8sServiceHost":       "localhost",
		"k8sServicePort":       int64(7445),
		"cgroup": map[string]any{
			"autoMount": map[string]any{"enabled": false},
			"hostRoot":  "/sys/fs/cgroup",
		},
		"securityContext": map[string]any{
			"privileged": true,
			"capabilities": map[string]any{
				"ciliumAgent": []any{
					"BPF", "CHOWN", "DAC_OVERRIDE", "FOWNER", "IPC_LOCK", "KILL", "NET_ADMIN",
					"NET_RAW", "PERFMON", "SETGID", "SETUID", "SYS_ADMIN", "SYS_RESOURCE",
				},
				"cleanCiliumState": []any{"NET_ADMIN", "SYS_ADMIN", "SYS_RESOURCE"},
			},
		},
	}
}

// CNIObject renders the CNI's HelmChartProxy <cluster>-cilium, selecting the
// cluster by its name label; nil when the stack installs no CNI. It sets no
// reconcileStrategy: CAAPH's webhook refuses a change of it on an existing
// proxy, and the default is the one talos's proxies run.
func (s TinkerbellTalosStack) CNIObject(c StackCluster) (*unstructured.Unstructured, error) {
	if s.CNI == nil {
		return nil, nil
	}
	values := ciliumTalosValues()
	if s.CNI.Values != "" {
		var user map[string]any
		if err := yaml.Unmarshal([]byte(s.CNI.Values), &user); err != nil {
			return nil, fmt.Errorf("cni.cilium.values: not a YAML map: %w", err)
		}
		maps.Copy(values, user)
	}
	rendered, err := yaml.Marshal(values)
	if err != nil {
		return nil, fmt.Errorf("cni.cilium.values: %w", err)
	}
	repository := s.CNI.Repository
	if repository == "" {
		repository = DefaultCiliumRepository
	}
	spec := map[string]any{
		"clusterSelector": map[string]any{
			"matchLabels": map[string]any{clusterNameLabel: c.Name},
		},
		"repoURL":        repository,
		"chartName":      "cilium",
		"releaseName":    "cilium",
		"namespace":      "kube-system",
		"valuesTemplate": string(rendered),
		"options":        map[string]any{"wait": true, "timeout": "10m0s"},
	}
	if s.CNI.Version != "" {
		spec["version"] = s.CNI.Version
	}
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	obj.SetAPIVersion("addons.cluster.x-k8s.io/v1alpha1")
	obj.SetKind("HelmChartProxy")
	obj.SetName(c.Name + "-cilium")
	obj.SetNamespace(c.Namespace)
	return obj, nil
}
