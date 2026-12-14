// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"regexp"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

// stackMachines are three control planes, as a configuration's
// control_plane.machines: the first by name is the seed.
func stackMachines() []StackMachine {
	var out []StackMachine
	for i, name := range []string{"cp-a", "cp-b", "cp-c"} {
		out = append(out, StackMachine{
			Name:    name,
			MAC:     "02:00:00:00:00:0" + string(rune('1'+i)),
			IP:      "10.1.40.2" + string(rune('1'+i)),
			Role:    "controlplane",
			Variant: "amd64_amd",
			BMC: &StackBMC{
				Host:     "10.0.147.1" + string(rune('1'+i)),
				Protocol: BMCProtocolRedfish,
				Username: "admin",
				Password: "secret",
			},
		})
	}
	return out
}

var hardwareName = regexp.MustCompile(`(?m)^kind: Hardware\nmetadata:\n(?:  .*\n)*?  name: (\S+)`)

// hardwareApplied lists the Hardware names applied to the named cluster.
func hardwareApplied(calls []struct {
	Cluster  *Cluster
	Manifest []byte
}, cluster string,
) []string {
	var out []string
	for _, c := range calls {
		if c.Cluster.Name != cluster {
			continue
		}
		for _, m := range hardwareName.FindAllStringSubmatch(string(c.Manifest), -1) {
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestManager_CreateCluster_AppliesTheSeedFirst(t *testing.T) {
	client, _ := newFakeObjectClient(t)
	mgr, pm := newPivotMocksWith(
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	opts := pivotOptions()
	opts.Inventory = nil
	opts.ManageInventory = false
	opts.BootstrapMachine = ""
	opts.Machines = stackMachines()
	opts.SeedMachine = "cp-a"
	opts.NodeNetwork = NetworkSeed{Prefix: 24, Gateway: "10.1.40.1"}
	if _, err := mgr.CreateCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got := hardwareApplied(pm.applier.ApplyCalls, "tinkerbell-bm-bootstrap"); !slices.Equal(
		got,
		[]string{"cp-a"},
	) {
		t.Errorf("before the move only the seed's Hardware is applied; got %v", got)
	}
	after := hardwareApplied(pm.applier.ApplyCalls, "bm")
	for _, want := range []string{"cp-b", "cp-c"} {
		if !slices.Contains(after, want) {
			t.Errorf("after the move %s is applied; got %v", want, after)
		}
	}
}

// Without a pivot (a cluster on a management cluster) every machine goes
// on in the one apply.
func TestManager_CreateCluster_AppliesEveryMachineWithoutAPivot(t *testing.T) {
	client, _ := newFakeObjectClient(t)
	mgr, pm := newPivotMocksWith(
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	opts := pivotOptions()
	opts.SelfManaged = false
	opts.ManagementKubeconfig = "/tmp/mgmt"
	opts.Inventory = nil
	opts.ManageInventory = false
	opts.BootstrapMachine = ""
	opts.Machines = stackMachines()
	opts.SeedMachine = "cp-a"
	if _, err := mgr.CreateCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got := hardwareApplied(pm.applier.ApplyCalls, "management"); !slices.Equal(
		got,
		[]string{"cp-a", "cp-b", "cp-c"},
	) {
		t.Errorf("machines applied = %v, want all three", got)
	}
}

// Destroying a cluster on a management cluster removes the objects its
// stack rendered there, as it removes its management manifests.
func TestManager_DeleteCluster_DeletesTheStackObjects(t *testing.T) {
	task := &unstructured.Unstructured{Object: map[string]any{}}
	task.SetAPIVersion("tinkerbell.org/v1alpha2")
	task.SetKind("Task")
	task.SetNamespace("tinkerbell")
	task.SetName("talos-install")
	client, fake := newFakeObjectClient(t, task)
	mgr := NewManager(
		WithApplier(&MockApplier{}),
		WithWaiter(&MockWaiter{}),
		WithManifestGenerator(NewManifestGenerator(staticKinds{stackRenderCatalog(t)})),
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	stack := StackInputs{Stack: renderTalosStack()}
	err := mgr.DeleteCluster(context.Background(), DeleteClusterOptions{
		Name:                 "talos",
		Namespace:            "tinkerbell",
		ManagementKubeconfig: "/tmp/mgmt",
		Spec:                 CreateClusterOptions{Name: "talos", Stack: &stack},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = fake.Resource(schema.GroupVersionResource{
		Group: "tinkerbell.org", Version: "v1alpha2", Resource: "tasks",
	}).Namespace("tinkerbell").Get(context.Background(), "talos-install", metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("the install Task outlived the cluster: %v", err)
	}
}

// The control plane's BMC passwords go under the credentials manager, after
// the machines' own apply, so an apply that sends none leaves them in place.
func TestManager_CreateCluster_SendsPasswordsUnderTheCredentialsManager(t *testing.T) {
	client, fake := newFakeObjectClient(t)
	mgr, _ := newPivotMocksWith(
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	opts := pivotOptions()
	opts.SelfManaged = false
	opts.ManagementKubeconfig = "/tmp/mgmt"
	opts.Inventory = nil
	opts.ManageInventory = false
	opts.BootstrapMachine = ""
	opts.Machines = stackMachines()
	opts.Machines[1].BMC.Password = ""
	if _, err := mgr.CreateCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	var sent []string
	for _, a := range fake.Actions() {
		p, ok := a.(k8stesting.PatchActionImpl)
		if ok && p.PatchOptions.FieldManager == CredentialsFieldManager(client.FieldManager()) {
			sent = append(sent, p.GetName())
		}
	}
	slices.Sort(sent)
	if !slices.Equal(sent, []string{"cp-a-auth", "cp-c-auth"}) {
		t.Errorf("passwords sent = %v, want cp-a-auth and cp-c-auth", sent)
	}
}
