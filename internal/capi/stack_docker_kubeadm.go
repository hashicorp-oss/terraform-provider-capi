// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

// DockerKubeadmStack is CAPD with kubeadm control plane and bootstrap, for
// tests: a ClusterClass with no variables or patches, the placeholder worker
// class, and the control plane's machine template. The KubeadmControlPlane
// template's kubeadmConfigSpec comes from providerDefaults, which the
// generator merges under every spec.
type DockerKubeadmStack struct {
	ControlPlane DockerKubeadmControlPlane
}

// DockerKubeadmControlPlane is the docker_kubeadm control plane.
type DockerKubeadmControlPlane struct {
	Replicas int64
	// RolloutStrategy is KubeadmControlPlane's rollout.strategy.type; ""
	// leaves Cluster API's default.
	RolloutStrategy string
	HealthCheck     HealthCheck
	Deletion        Deletion
}

var _ Stack = DockerKubeadmStack{}

// Options renders the docker_kubeadm cluster: the class, its templates and
// the topology Cluster.
func (s DockerKubeadmStack) Options(c StackCluster, _ *KindCatalog) (GenerateOptions, error) {
	placeholder, err := s.WorkerClass(c, placeholderPool())
	if err != nil {
		return GenerateOptions{}, err
	}
	providers := ProviderSet{}
	providers.Add(ProviderConfig{Name: "docker", Type: ProviderTypeInfrastructure})
	providers.Add(ProviderConfig{Name: "kubeadm", Type: ProviderTypeControlPlane})
	providers.Add(ProviderConfig{Name: "kubeadm", Type: ProviderTypeBootstrap})
	var cpSpec map[string]any
	if s.ControlPlane.RolloutStrategy != "" {
		cpSpec = map[string]any{"rollout": map[string]any{
			"strategy": map[string]any{"type": s.ControlPlane.RolloutStrategy},
		}}
	}
	return GenerateOptions{
		ClusterName:       c.Name,
		Namespace:         c.Namespace,
		KubernetesVersion: c.KubernetesVersion,
		Providers:         providers,
		Network:           c.Network,
		Infrastructure:    InfrastructureSpec{Provider: "docker"},
		ControlPlane: ControlPlaneSpec{
			Provider:     "kubeadm",
			Replicas:     new(s.ControlPlane.Replicas),
			TemplateSpec: map[string]any{},
			Spec:         cpSpec,
		},
		Class: &ClassSpec{
			Workers: map[string]WorkerClassSpec{
				PlaceholderWorkerClass: placeholder,
			},
			ControlPlaneDeletion:    s.ControlPlane.Deletion.Render(),
			ControlPlaneHealthCheck: s.ControlPlane.HealthCheck.Render(),
		},
	}, nil
}

// WorkerClass renders a pool's worker class: an empty DockerMachineTemplate
// and a KubeadmConfigTemplate, whose spec needs at least one property.
func (DockerKubeadmStack) WorkerClass(_ StackCluster, p PoolSpec) (WorkerClassSpec, error) {
	return WorkerClassSpec{
		MachineSpec:   map[string]any{},
		BootstrapSpec: map[string]any{"format": "cloud-config"},
		Deletion:      p.Deletion.Render(),
		HealthCheck:   p.HealthCheck.Render(),
	}, nil
}

// PoolVariables is nil: the docker_kubeadm class defines no variables.
func (DockerKubeadmStack) PoolVariables(PoolOverrides) ([]any, error) { return nil, nil }
