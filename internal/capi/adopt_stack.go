// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Importing a cluster into its stack (design §5.4): the live class, its
// templates, the install Task and the control planes' Hardware read back as
// the typed stack, and a re-render of the cluster's own objects compared
// with the live ones.

// stackTaskGVK is the Tinkerbell Task a stack's install Task is.
var stackTaskGVK = schema.FromAPIVersionAndKind(stackHardwareAPIVersion, "Task")

// talosActionImages are the install Task actions whose images name the
// Talos Tinkerbell actions' repository and tag.
var talosActionImages = []string{"taloscmdline", "talosmeta"}

// TinkerbellTalosInputs reads a topology cluster rendered by the
// tinkerbell_talos stack back into the stack: the five class variables, the
// control plane's size and rollout (TalosControlPlaneTemplate), the class's
// control-plane health check and deletion bounds, the install Task's
// actions (repository and tag from their images) and the control planes'
// Hardware (no password: it is write-only; no seed: CAPT and Tinkerbell
// own the network interface once it exists). The install Task and the
// Hardware are read, never compared (B5, B2): a Task that differs from the
// stack's is rewritten by the first apply and rolls nothing. A missing
// install Task leaves the actions empty for the configuration to set.
func (l *LiveCluster) TinkerbellTalosInputs(
	ctx context.Context,
	client *ObjectClient,
) (TinkerbellTalosStack, []StackMachine, error) {
	what := fmt.Sprintf("Cluster %s/%s", l.Cluster.GetNamespace(), l.Cluster.GetName())
	if l.Class == nil {
		return TinkerbellTalosStack{}, nil, fmt.Errorf(
			"%s is not a topology cluster; capi_cluster imports a cluster its stack rendered", what,
		)
	}
	base, _, err := StackFromLive(
		l.Cluster, l.Class, l.Templates[RoleControlPlaneMachine], l.catalog,
	)
	if err != nil {
		return TinkerbellTalosStack{}, nil, err
	}
	s, ok := base.(TinkerbellTalosStack)
	if !ok {
		return TinkerbellTalosStack{}, nil, fmt.Errorf(
			"%s: its class is not the tinkerbell_talos stack's; import reads that stack only", what,
		)
	}
	topology, _, _ := unstructured.NestedMap(l.Cluster.Object, "spec", "topology")
	if err := s.readVariables(topologyVariables(topology)); err != nil {
		return TinkerbellTalosStack{}, nil, fmt.Errorf("%s: %w", what, err)
	}
	s.ControlPlane.Replicas = 1
	if r, ok, _ := unstructured.NestedInt64(
		l.Cluster.Object, "spec", "topology", "controlPlane", "replicas",
	); ok {
		s.ControlPlane.Replicas = r
	}
	s.ControlPlane.RolloutStrategy, _, _ = unstructured.NestedString(
		templateSpecOf(l.Templates[RoleControlPlaneTemplate]), "rolloutStrategy", "type",
	)
	if s.ControlPlane.RolloutStrategy == "" {
		s.ControlPlane.RolloutStrategy = "RollingUpdate"
	}
	hc, _, _ := unstructured.NestedMap(l.Class.Object, "spec", "controlPlane", "healthCheck")
	s.ControlPlane.HealthCheck = HealthCheckFromLive(hc)
	deletion, _, _ := unstructured.NestedMap(l.Class.Object, "spec", "controlPlane", "deletion")
	s.ControlPlane.Deletion = DeletionFromLive(deletion)

	namespace := l.Cluster.GetNamespace()
	task, err := client.Get(ctx, stackTaskGVK, namespace, s.InstallTask)
	switch {
	case errors.Is(err, ErrObjectNotFound):
	case err != nil:
		return TinkerbellTalosStack{}, nil, fmt.Errorf(
			"reading Task %s/%s: %w", namespace, s.InstallTask, err,
		)
	default:
		s.Actions = actionsFromTask(task)
	}

	machines, err := ReadStackMachines(
		ctx, client, namespace, tinkerbellRoleLabel+"=controlplane",
	)
	if err != nil {
		return TinkerbellTalosStack{}, nil, err
	}
	return s, machines, nil
}

// readVariables reads the class variables the stack renders: talosVersion,
// imageFactory, strategicPatches and ipPool (which names the address pool).
// workerStrategicPatches is the pools' (their topology entries override it).
func (s *TinkerbellTalosStack) readVariables(vars map[string]any) error {
	if v, ok := vars[talosVariableVersion]; ok {
		version, isString := v.(string)
		if !isString {
			return fmt.Errorf("variable %s is a %T, not a string", talosVariableVersion, v)
		}
		s.Talos.Version = version
	}
	if v, ok := vars[talosVariableImage]; ok {
		o, err := PoolOverridesFromLive(map[string]any{talosVariableImage: v})
		if err != nil {
			return err
		}
		s.Talos.Image = *o.TalosImage
	}
	if v, ok := vars[talosVariablePatches]; ok {
		if _, isList := v.([]any); !isList {
			return fmt.Errorf("variable %s is a %T, not a list", talosVariablePatches, v)
		}
		s.Talos.ConfigPatches = anyStrings(v)
	}
	if v, ok := vars[talosVariableIPPool]; ok {
		pool, isString := v.(string)
		if !isString {
			return fmt.Errorf("variable %s is a %T, not a string", talosVariableIPPool, v)
		}
		if pool != "" {
			s.Addresses.Name = pool
		}
	}
	return nil
}

// actionsFromTask reads the actions' repository and tag from the first
// Talos action image (`<repository>/<action>:<tag>`) the Task runs.
func actionsFromTask(task *unstructured.Unstructured) TinkerbellActions {
	actions, _, _ := unstructured.NestedSlice(task.Object, "spec", "actions")
	for _, a := range actions {
		m, _ := a.(map[string]any)
		image, _ := m["image"].(string)
		for _, name := range talosActionImages {
			repo, tag, found := strings.Cut(image, "/"+name+":")
			if found && repo != "" && tag != "" {
				return TinkerbellActions{Repository: repo, Tag: tag}
			}
		}
	}
	return TinkerbellActions{}
}

// HealthCheckFromLive reads a ClusterClass health check back as Render
// writes it. A triggerIf of zero with no maxInFlight is a disabled
// remediation; no remediation at all is an enabled one with Cluster API's
// defaults.
func HealthCheckFromLive(hc map[string]any) HealthCheck {
	var out HealthCheck
	if hc == nil {
		return out
	}
	seconds := func(v any) time.Duration { return time.Duration(int64Of(v)) * time.Second }
	checks, _, _ := unstructured.NestedMap(hc, "checks")
	out.NodeStartupTimeout = seconds(checks["nodeStartupTimeoutSeconds"])
	conditions, _, _ := unstructured.NestedSlice(checks, "unhealthyNodeConditions")
	for _, c := range conditions {
		m, _ := c.(map[string]any)
		if m["type"] == "Ready" {
			out.UnhealthyTimeout = seconds(m["timeoutSeconds"])
			break
		}
	}
	remediation, _, _ := unstructured.NestedMap(hc, "remediation")
	trigger, hasTrigger := remediation["triggerIf"].(map[string]any)
	inFlight, hasInFlight := remediation["maxInFlight"]
	maxUnhealthy, hasMax := trigger["unhealthyLessThanOrEqualTo"]
	if hasTrigger && hasMax && int64Of(maxUnhealthy) == 0 && !hasInFlight {
		return out
	}
	out.Remediation.Enabled = true
	if hasTrigger && hasMax {
		out.Remediation.MaxUnhealthy = new(int64Of(maxUnhealthy))
	}
	if hasInFlight {
		out.Remediation.MaxInFlight = new(int64Of(inFlight))
	}
	return out
}

// DeletionFromLive reads a ClusterClass deletion back as Render writes it.
func DeletionFromLive(d map[string]any) Deletion {
	return Deletion{
		DrainTimeout: time.Duration(int64Of(d["nodeDrainTimeoutSeconds"])) * time.Second,
		VolumeDetachTimeout: time.Duration(
			int64Of(d["nodeVolumeDetachTimeoutSeconds"]),
		) * time.Second,
	}
}

// ReadStackMachines reads the v1alpha2 Hardware selector matches in
// namespace back as machines, sorted by name, each BMC username from the
// Secret its Hardware names (none when the Secret is gone). Passwords are
// write-only and never read.
func ReadStackMachines(
	ctx context.Context,
	client *ObjectClient,
	namespace, selector string,
) ([]StackMachine, error) {
	list, err := client.List(ctx, stackHardwareGVK, namespace, selector)
	if err != nil {
		return nil, fmt.Errorf("listing Hardware %s in %s: %w", selector, namespace, err)
	}
	out := make([]StackMachine, 0, len(list))
	for i := range list {
		m, secret := StackMachineFromLive(&list[i])
		if m.BMC != nil && secret != "" {
			if m.BMC.Username, err = bmcUsername(ctx, client, namespace, secret); err != nil {
				return nil, err
			}
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// bmcUsername reads the username of a BMC Secret, "" when it is gone.
func bmcUsername(
	ctx context.Context,
	client *ObjectClient,
	namespace, secret string,
) (string, error) {
	obj, err := client.Get(ctx, SecretGVK, namespace, secret)
	if errors.Is(err, ErrObjectNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading Secret %s/%s: %w", namespace, secret, err)
	}
	encoded, _, _ := unstructured.NestedString(obj.Object, "data", "username")
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("the username in Secret %s/%s is not base64", namespace, secret)
	}
	return string(raw), nil
}

// stackOwnRoles are the templates a stack renders for the cluster itself;
// the worker classes' are the pools'.
var stackOwnRoles = []string{
	RoleClusterTemplate, RoleControlPlaneTemplate, RoleControlPlaneMachine,
}

// StackRecord re-renders the cluster's own objects from s and compares
// them with the live ones: each of the cluster's templates, and the
// ClusterClass without its worker classes (pools own those) and with the
// live worker patch selectors read as the stack's "*". Equal, it returns
// the record a first apply keeps the live names under, and the kinds in
// use; any difference refuses the import, naming the object and the keys.
func (l *LiveCluster) StackRecord(
	s Stack,
) (map[string]RecordedTemplate, map[string]string, error) {
	c := stackClusterFromLive(l.Cluster)
	c.Network = readNetwork(l.Cluster.Object)
	opts, err := s.Options(c, l.catalog)
	if err != nil {
		return nil, nil, err
	}
	gen := NewManifestGenerator(staticKinds{l.catalog})
	out, err := gen.Render(context.Background(), &Cluster{}, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("rendering the imported stack: %w", err)
	}
	byName, err := renderedByName(out.Manifest)
	if err != nil {
		return nil, nil, err
	}
	var problems []string
	recorded := map[string]RecordedTemplate{}
	for _, role := range stackOwnRoles {
		live := l.Templates[role]
		rec, ok := out.Templates[role]
		rendered := byName[rec.Kind+"/"+rec.Name]
		if live == nil || !ok || rendered == nil {
			problems = append(problems, fmt.Sprintf("the %s template: none rendered", role))
			continue
		}
		if p := templateDiffers(live, rendered); p != "" {
			problems = append(problems, p)
			continue
		}
		recorded[role] = RecordedTemplate{
			Name:       live.GetName(),
			Hash:       rec.Hash,
			APIVersion: live.GetAPIVersion(),
			Kind:       live.GetKind(),
		}
	}
	if len(problems) == 0 {
		// Under the live names, the class references what it has live.
		opts.Recorded = recorded
		out, err = gen.Render(context.Background(), &Cluster{}, opts)
		if err != nil {
			return nil, nil, fmt.Errorf("rendering the imported stack: %w", err)
		}
		if byName, err = renderedByName(out.Manifest); err != nil {
			return nil, nil, err
		}
		if p := l.classDiffers(byName); p != "" {
			problems = append(problems, p)
		}
	}
	if len(problems) > 0 {
		return nil, nil, errors.New(strings.Join(problems, "; "))
	}
	kinds := map[string]string{
		KindRoleInfrastructure: l.Templates[RoleClusterTemplate].GetKind(),
		KindRoleControlPlane:   l.Templates[RoleControlPlaneTemplate].GetKind(),
	}
	if k := out.Kinds[KindRoleBootstrap]; k != "" {
		kinds[KindRoleBootstrap] = k
	}
	return recorded, kinds, nil
}

// renderedByName indexes a rendered manifest by kind and name.
func renderedByName(manifest []byte) (map[string]*unstructured.Unstructured, error) {
	objs, err := DecodeDocuments(manifest)
	if err != nil {
		return nil, err
	}
	out := map[string]*unstructured.Unstructured{}
	for _, o := range objs {
		out[o.GetKind()+"/"+o.GetName()] = o
	}
	return out, nil
}

// templateDiffers describes how re-rendering a live template changes its
// spec, "" when it does not.
func templateDiffers(live, rendered *unstructured.Unstructured) string {
	keys := differingKeys(templateSpecOf(rendered), templateSpecOf(live))
	if len(keys) == 0 {
		return ""
	}
	return fmt.Sprintf(
		"%s %s: re-rendering it from the imported inputs changes %s; adopting it would roll its machines",
		live.GetKind(),
		live.GetName(),
		strings.Join(keys, ", "),
	)
}

// classDiffers describes how the rendered ClusterClass differs from the
// live one outside its worker classes, "" when it does not.
func (l *LiveCluster) classDiffers(byName map[string]*unstructured.Unstructured) string {
	what := fmt.Sprintf("ClusterClass %s/%s", l.Class.GetNamespace(), l.Class.GetName())
	rendered := byName["ClusterClass/"+l.Class.GetName()]
	if rendered == nil {
		return fmt.Sprintf("%s: the stack renders a class named %s", what, l.Cluster.GetName())
	}
	spec := func(cc *unstructured.Unstructured) map[string]any {
		s, _, _ := unstructured.NestedMap(cc.Object, "spec")
		delete(s, "workers")
		return s
	}
	keys := differingKeys(spec(rendered), spec(everyWorkerSelector(l.Class)))
	if len(keys) == 0 {
		return ""
	}
	return fmt.Sprintf(
		"%s: re-rendering it from the imported inputs changes %s",
		what, strings.Join(keys, ", "),
	)
}

// everyWorkerSelector is class with each patch's worker selector reading
// "*", as the stack renders it: the live talos class names each worker
// class, which patches the same templates.
func everyWorkerSelector(class *unstructured.Unstructured) *unstructured.Unstructured {
	out := class.DeepCopy()
	patches, _, _ := unstructured.NestedSlice(out.Object, "spec", "patches")
	for _, p := range patches {
		patch, _ := p.(map[string]any)
		defs, _, _ := unstructured.NestedSlice(patch, "definitions")
		for _, d := range defs {
			def, _ := d.(map[string]any)
			if _, found, _ := unstructured.NestedSlice(
				def, "selector", "matchResources", "machineDeploymentClass", "names",
			); found {
				_ = unstructured.SetNestedSlice(def, []any{"*"},
					"selector", "matchResources", "machineDeploymentClass", "names")
			}
		}
		_ = unstructured.SetNestedSlice(patch, defs, "definitions")
	}
	_ = unstructured.SetNestedSlice(out.Object, patches, "spec", "patches")
	return out
}
