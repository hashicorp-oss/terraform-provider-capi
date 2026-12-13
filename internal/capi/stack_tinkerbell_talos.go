// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"fmt"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// TinkerbellTalosStack is Talos on bare metal provisioned by Tinkerbell: the
// ClusterClass with five variables (talosVersion, imageFactory,
// strategicPatches, workerStrategicPatches, ipPool) and one patch per
// variable, the TinkerbellClusterTemplate, the TalosControlPlaneTemplate and
// the control plane's TinkerbellMachineTemplate. Worker patches select every
// worker class (`"*"`), so a pool never touches the class's patches; a pool's
// values reach its templates through its topology entry's variable
// overrides.
type TinkerbellTalosStack struct {
	Talos TalosSettings
	// InstallTask is the Tinkerbell Task that installs Talos; "" is
	// "<cluster>-install".
	InstallTask string
	// Actions are the Talos Tinkerbell actions the install Task runs.
	Actions      TinkerbellActions
	Addresses    AddressPool
	ControlPlane TinkerbellTalosControlPlane
	// CNI is the cluster's network plugin; nil installs none.
	CNI *CiliumCNI
}

// TalosSettings are the cluster's Talos version, image and the control
// planes' strategic patches.
type TalosSettings struct {
	Version       string
	Image         TalosImage
	ConfigPatches []string
}

// TalosImage is an Image Factory schematic.
type TalosImage struct {
	Extensions      []string
	ExtraKernelArgs []string
	Overlay         *TalosOverlay
	Bootloader      string
}

// TalosOverlay is a schematic's board overlay.
type TalosOverlay struct {
	Name  string
	Image string
}

// TinkerbellTalosControlPlane is the control plane's size, rollout, health
// check and machine deletion bounds.
type TinkerbellTalosControlPlane struct {
	Replicas int64
	// RolloutStrategy is "OnDelete" or "RollingUpdate"; either way the
	// control plane never surges (a single VIP, no spare boards).
	RolloutStrategy string
	HealthCheck     HealthCheck
	Deletion        Deletion
}

const (
	talosVariableVersion       = "talosVersion"
	talosVariableImage         = "imageFactory"
	talosVariablePatches       = "strategicPatches"
	talosVariableWorkerPatches = "workerStrategicPatches"
	talosVariableIPPool        = "ipPool"

	tinkerbellRoleLabel    = "tinkerbell.org/role"
	tinkerbellVariantLabel = "tinkerbell.org/variant"
)

var _ Stack = TinkerbellTalosStack{}

// Options renders the stack's cluster-owned objects as GenerateOptions, with
// the placeholder worker class as the only worker class; WorkerClass renders
// each pool's.
func (s TinkerbellTalosStack) Options(c StackCluster, kinds *KindCatalog) (GenerateOptions, error) {
	selectors, err := talosSelectors(kinds)
	if err != nil {
		return GenerateOptions{}, err
	}
	placeholder, err := s.WorkerClass(c, placeholderPool())
	if err != nil {
		return GenerateOptions{}, err
	}
	providers := ProviderSet{}
	providers.Add(ProviderConfig{Name: "tinkerbell", Type: ProviderTypeInfrastructure})
	providers.Add(ProviderConfig{Name: "talos", Type: ProviderTypeControlPlane})
	providers.Add(ProviderConfig{Name: "talos", Type: ProviderTypeBootstrap})
	return GenerateOptions{
		ClusterName:       c.Name,
		Namespace:         c.Namespace,
		KubernetesVersion: c.KubernetesVersion,
		Providers:         providers,
		Network:           c.Network,
		Infrastructure:    InfrastructureSpec{Provider: "tinkerbell"},
		ControlPlane: ControlPlaneSpec{
			Provider:     "talos",
			Replicas:     new(s.ControlPlane.Replicas),
			TemplateSpec: s.machineSpec(c, requiredRole("controlplane")),
			Spec: map[string]any{
				"controlPlaneConfig": map[string]any{
					"controlplane": map[string]any{"generateType": "controlplane"},
				},
				// CACPPT rejects a nil rollingUpdate, OnDelete included.
				"rolloutStrategy": map[string]any{
					"type":          s.ControlPlane.RolloutStrategy,
					"rollingUpdate": map[string]any{"maxSurge": int64(0)},
				},
				// CACPPT's defaults, written out.
				"remediation": map[string]any{
					"maxRetry":                int64(3),
					"retryPeriodSeconds":      int64(300),
					"minHealthyPeriodSeconds": int64(3600),
				},
			},
		},
		Class: &ClassSpec{
			Variables: talosVariables(),
			Patches:   talosPatches(selectors),
			Workers: map[string]WorkerClassSpec{
				PlaceholderWorkerClass: placeholder,
			},
			ControlPlaneDeletion:    s.ControlPlane.Deletion.Render(),
			ControlPlaneHealthCheck: s.ControlPlane.HealthCheck.Render(),
		},
		Variables: map[string]any{
			talosVariableVersion:       s.Talos.Version,
			talosVariableImage:         s.Talos.Image.render(),
			talosVariablePatches:       stringsToAny(s.Talos.ConfigPatches),
			talosVariableWorkerPatches: []any{},
			talosVariableIPPool:        s.Addresses.Name,
		},
	}, nil
}

// WorkerClass is a pool's worker class: its TinkerbellMachineTemplate selects
// the pool's boards, and preferably workers.
func (s TinkerbellTalosStack) WorkerClass(c StackCluster, p PoolSpec) (WorkerClassSpec, error) {
	required := []any{map[string]any{"labelSelector": map[string]any{"matchLabels": map[string]any{
		tinkerbellRoleLabel:    "worker",
		tinkerbellVariantLabel: p.Variant,
	}}}}
	if p.AllowDiscovered {
		required = append(required, map[string]any{"labelSelector": map[string]any{
			"matchExpressions": []any{
				map[string]any{
					"key":      "tinkerbell.org/auto-discovered",
					"operator": "In",
					"values":   []any{"true"},
				},
				map[string]any{"key": tinkerbellRoleLabel, "operator": "DoesNotExist"},
			},
		}})
	}
	affinity := map[string]any{
		"required": required,
		"preferred": []any{map[string]any{
			"weight": int64(100),
			"hardwareAffinityTerm": map[string]any{"labelSelector": map[string]any{
				"matchLabels": map[string]any{tinkerbellRoleLabel: "worker"},
			}},
		}},
	}
	return WorkerClassSpec{
		MachineSpec:   s.machineSpec(c, affinity),
		BootstrapSpec: map[string]any{"generateType": "worker"},
		Deletion:      p.Deletion.Render(),
		HealthCheck:   p.HealthCheck.Render(),
	}, nil
}

// PoolVariables are a pool's overrides of the imageFactory and
// workerStrategicPatches class variables, which the stack's "*" worker
// patches carry into the pool's templates.
func (s TinkerbellTalosStack) PoolVariables(p PoolOverrides) ([]any, error) {
	var out []any
	if p.TalosImage != nil {
		out = append(
			out,
			map[string]any{"name": talosVariableImage, "value": p.TalosImage.render()},
		)
	}
	if len(p.ConfigPatches) > 0 {
		out = append(out, map[string]any{
			"name":  talosVariableWorkerPatches,
			"value": stringsToAny(p.ConfigPatches),
		})
	}
	return out, nil
}

// machineSpec is a TinkerbellMachineTemplate spec: the install Task,
// netboot, the hardware affinity and the address pool (the ipPool variable
// patches its name in).
func (s TinkerbellTalosStack) machineSpec(c StackCluster, affinity map[string]any) map[string]any {
	task := s.InstallTask
	if task == "" {
		task = c.Name + "-install"
	}
	return map[string]any{
		"tasks": []any{map[string]any{
			"name":    "install",
			"taskRef": map[string]any{"name": task, "namespace": c.Namespace},
		}},
		"bootOptions":      map[string]any{"bootMode": "netboot"},
		"hardwareAffinity": affinity,
		"addressFromPool": map[string]any{
			"apiGroup": s.Addresses.APIGroup,
			"kind":     s.Addresses.Kind,
			"name":     s.Addresses.Name,
		},
	}
}

func requiredRole(role string) map[string]any {
	return map[string]any{"required": []any{map[string]any{"labelSelector": map[string]any{
		"matchLabels": map[string]any{tinkerbellRoleLabel: role},
	}}}}
}

func (i TalosImage) render() map[string]any {
	out := map[string]any{}
	if len(i.Extensions) > 0 {
		out["extensions"] = stringsToAny(i.Extensions)
	}
	if len(i.ExtraKernelArgs) > 0 {
		out["extraKernelArgs"] = stringsToAny(i.ExtraKernelArgs)
	}
	if i.Overlay != nil {
		out["overlay"] = map[string]any{"name": i.Overlay.Name, "image": i.Overlay.Image}
	}
	if i.Bootloader != "" {
		out["bootloader"] = i.Bootloader
	}
	return out
}

func stringsToAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// talosSelectorSet are the templates the stack's patches select, at the
// versions the installed providers serve.
type talosSelectorSet struct {
	controlPlane, controlPlaneMachine, workerConfig, workerMachine map[string]any
}

func talosSelectors(kinds *KindCatalog) (talosSelectorSet, error) {
	resolve := func(key ProviderKey, suffix string) (schema.GroupVersionKind, error) {
		gvk, err := kinds.Resolve(key, suffix)
		if err != nil {
			return gvk, fmt.Errorf(
				"the tinkerbell_talos stack needs %s's %s: %w",
				key.Name,
				suffix,
				err,
			)
		}
		return gvk, nil
	}
	cp, err := resolve(ProviderKey{ProviderTypeControlPlane, "talos"}, "ControlPlaneTemplate")
	if err != nil {
		return talosSelectorSet{}, err
	}
	machine, err := resolve(
		ProviderKey{ProviderTypeInfrastructure, "tinkerbell"},
		"MachineTemplate",
	)
	if err != nil {
		return talosSelectorSet{}, err
	}
	config, err := resolve(ProviderKey{ProviderTypeBootstrap, "talos"}, "ConfigTemplate")
	if err != nil {
		return talosSelectorSet{}, err
	}
	selector := func(gvk schema.GroupVersionKind, match map[string]any) map[string]any {
		return map[string]any{
			"apiVersion":     gvk.GroupVersion().String(),
			"kind":           gvk.Kind,
			"matchResources": match,
		}
	}
	controlPlane := map[string]any{"controlPlane": true}
	everyWorker := func() map[string]any {
		return map[string]any{"machineDeploymentClass": map[string]any{"names": []any{"*"}}}
	}
	return talosSelectorSet{
		controlPlane:        selector(cp, controlPlane),
		controlPlaneMachine: selector(machine, map[string]any{"controlPlane": true}),
		workerConfig:        selector(config, everyWorker()),
		workerMachine:       selector(machine, everyWorker()),
	}, nil
}

func stringArraySchema() map[string]any {
	return map[string]any{"openAPIV3Schema": map[string]any{
		"type":  "array",
		"items": map[string]any{"type": "string"},
	}}
}

// talosVariables are the class's variables and their schemas.
func talosVariables() []any {
	variable := func(name string, schema map[string]any) map[string]any {
		return map[string]any{"name": name, "required": true, "schema": schema}
	}
	return []any{
		variable(talosVariableVersion, map[string]any{"openAPIV3Schema": map[string]any{
			"type":    "string",
			"pattern": `^v[0-9]+\.[0-9]+(\.[0-9]+)?$`,
		}}),
		variable(talosVariableImage, map[string]any{"openAPIV3Schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"extensions": map[string]any{
					"type":  "array",
					"items": map[string]any{"type": "string"},
				},
				"extraKernelArgs": map[string]any{
					"type":  "array",
					"items": map[string]any{"type": "string"},
				},
				"overlay": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name":  map[string]any{"type": "string"},
						"image": map[string]any{"type": "string"},
					},
					"required": []any{"name", "image"},
				},
				"bootloader": map[string]any{
					"type": "string",
					"enum": []any{"auto", "dual-boot", "grub", "sd-boot"},
				},
			},
		}}),
		variable(talosVariablePatches, stringArraySchema()),
		variable(talosVariableWorkerPatches, stringArraySchema()),
		variable(talosVariableIPPool, map[string]any{"openAPIV3Schema": map[string]any{
			"type":      "string",
			"minLength": int64(1),
		}}),
	}
}

// talosPatches is one patch per variable, each adding the value at the path
// CACPPT, CABPT or CAPT reads.
func talosPatches(sel talosSelectorSet) []any {
	definition := func(selector map[string]any, path, variable string) map[string]any {
		return map[string]any{
			"selector": selector,
			"jsonPatches": []any{map[string]any{
				"op":        "add",
				"path":      path,
				"valueFrom": map[string]any{"variable": variable},
			}},
		}
	}
	patch := func(name string, defs ...any) map[string]any {
		return map[string]any{"name": name, "definitions": defs}
	}
	const cpConfig = "/spec/template/spec/controlPlaneConfig/controlplane/"
	return []any{
		patch(talosVariableVersion,
			definition(sel.controlPlane, cpConfig+"talosVersion", talosVariableVersion),
			definition(sel.workerConfig, "/spec/template/spec/talosVersion", talosVariableVersion)),
		patch(talosVariableImage,
			definition(sel.controlPlane, cpConfig+"imageFactory", talosVariableImage),
			definition(sel.workerConfig, "/spec/template/spec/imageFactory", talosVariableImage)),
		patch(talosVariablePatches,
			definition(sel.controlPlane, cpConfig+"strategicPatches", talosVariablePatches)),
		patch(
			talosVariableWorkerPatches,
			definition(
				sel.workerConfig,
				"/spec/template/spec/strategicPatches",
				talosVariableWorkerPatches,
			),
		),
		patch(
			talosVariableIPPool,
			definition(
				sel.controlPlaneMachine,
				"/spec/template/spec/addressFromPool/name",
				talosVariableIPPool,
			),
			definition(
				sel.workerMachine,
				"/spec/template/spec/addressFromPool/name",
				talosVariableIPPool,
			),
		),
	}
}
