// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/clientcmd"
)

// The management cluster's stand-in for a capi_cluster ref: the token
// objects of a cluster named testAccManager, created by the test.
const (
	testAccManager   = "acc-manager"
	testAccNamespace = "default"
	testAccV7Cluster = "acc-v7"
)

// testAccManagementRef creates the scoped token of testAccManager on the
// acceptance management cluster (EnsureToken, as capi_cluster does after a
// pivot) and returns the reference capi_cluster.management.cluster takes,
// as HCL. The token objects are deleted when the test ends.
func testAccManagementRef(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	kubeconfig := testAccKubeconfig()
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	mgmt := &capi.Cluster{Name: testAccManager, KubeconfigPath: kubeconfig}
	client, err := capi.NewObjectClient(mgmt, "terraform-provider-capi/acc")
	if err != nil {
		t.Fatal(err)
	}
	sc := capi.StackCluster{Name: testAccManager, Namespace: testAccNamespace}
	if _, err := client.EnsureToken(ctx, capi.DockerKubeadmStack{}, sc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// In reverse: the Secret first, the ServiceAccount last.
		objs := capi.TokenObjects(testAccNamespace, testAccManager, nil)
		for i := len(objs) - 1; i >= 0; i-- {
			o := objs[i]
			if err := client.Delete(
				context.Background(), o.GroupVersionKind(), o.GetNamespace(), o.GetName(),
			); err != nil && !errors.Is(err, capi.ErrObjectNotFound) {
				t.Logf("deleting %s %s: %v", o.GetKind(), o.GetName(), err)
			}
		}
	})
	token, ca, err := capi.ReadToken(ctx, client, testAccNamespace, testAccManager)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{
      name           = %q
      namespace      = %q
      endpoint       = %q
      ca_certificate = %s
      token          = %q
    }`, testAccManager, testAccNamespace, cfg.Host, strconv.Quote(ca), token)
}

// TestAccClusterAndPools runs v7 end to end on the acceptance workflow's
// kind + CAPD management cluster: a docker_kubeadm capi_cluster managed
// through a scoped token, two pools, the kubeconfig ephemeral feeding a Helm
// release; then a pool removed, a topology entry taken from a pool into a
// capi_machine_deployment and moved back into a pool, and a destroy that
// finishes.
func TestAccClusterAndPools(t *testing.T) {
	testAccPreCheck(t)
	ref := testAccManagementRef(t)
	chart, err := filepath.Abs(filepath.Join("testdata", "acc", "chart"))
	if err != nil {
		t.Fatal(err)
	}
	both := testAccV7Config(ref, chart, testAccPool("a")+testAccPool("b"))
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		ExternalProviders: map[string]resource.ExternalProvider{
			"helm": {Source: "hashicorp/helm", VersionConstraint: "3.3.0"},
		},
		CheckDestroy: testAccClusterGone,
		Steps: []resource.TestStep{
			{
				Config: both,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("capi_cluster.test", "name", testAccV7Cluster),
					resource.TestCheckResourceAttrSet("capi_cluster.test", "ref.token"),
					resource.TestCheckResourceAttr("capi_node_pool.a", "class", "a"),
					resource.TestCheckResourceAttr("capi_node_pool.b", "class", "b"),
					resource.TestCheckResourceAttr("helm_release.test", "status", "deployed"),
					testAccTopologyPools("a", "b"),
				),
			},
			{
				// The configuration that was applied plans nothing.
				Config:   both,
				PlanOnly: true,
			},
			{
				Config: testAccV7Config(ref, chart, testAccPool("a")),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(
							"capi_node_pool.b", plancheck.ResourceActionDestroy,
						),
					},
				},
				Check: testAccTopologyPools("a"),
			},
			{
				// Pool b again, to hand its entry to a node group below.
				Config: both,
				Check:  testAccTopologyPools("a", "b"),
			},
			{
				// The entry leaves the pool's state, not the cluster, and
				// a capi_machine_deployment imports it: what a schema-6
				// configuration holds for a pool's entry.
				Config: testAccV7Config(ref, chart, testAccPool("a")+`
removed {
  from = capi_node_pool.b
  lifecycle { destroy = false }
}

import {
  to = capi_machine_deployment.b
  id = "`+testAccNamespace+`/`+testAccV7Cluster+`/b"
}

resource "capi_machine_deployment" "b" {
  cluster  = capi_cluster.test.ref
  name     = "b"
  class    = { name = "b" }
  replicas = 1
}
`),
				Check: testAccTopologyPools("a", "b"),
			},
			{
				// The moved block brings the entry back into a pool.
				Config: both + `
moved {
  from = capi_machine_deployment.b
  to   = capi_node_pool.b
}
`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(
							"capi_node_pool.b", plancheck.ResourceActionUpdate,
						),
					},
				},
				Check: testAccTopologyPools("a", "b"),
			},
		},
	})
}

// testAccV7Config is the docker_kubeadm cluster on the management ref, the
// kubeconfig ephemeral and a Helm release of chart, plus pools.
func testAccV7Config(ref, chart, pools string) string {
	return `
terraform {
  required_providers {
    helm = { source = "hashicorp/helm", version = "3.3.0" }
  }
}

resource "capi_cluster" "test" {
  name               = "` + testAccV7Cluster + `"
  namespace          = "` + testAccNamespace + `"
  kubernetes_version = "v1.31.0"

  stack         = { docker_kubeadm = {} }
  management    = { cluster = ` + ref + ` }
  control_plane = { replicas = 1 }

  timeouts = { delete = "15m" }
}

ephemeral "capi_kubeconfig" "test" {
  cluster = capi_cluster.test.ref
}

provider "helm" {
  kubernetes = {
    host                   = ephemeral.capi_kubeconfig.test.host
    cluster_ca_certificate = ephemeral.capi_kubeconfig.test.cluster_ca_certificate
    client_certificate     = ephemeral.capi_kubeconfig.test.client_certificate
    client_key             = ephemeral.capi_kubeconfig.test.client_key
  }
}

resource "helm_release" "test" {
  name      = "acc"
  chart     = ` + strconv.Quote(chart) + `
  namespace = "default"
  wait      = false
}
` + pools
}

// testAccPool is a one-machine pool named name.
func testAccPool(name string) string {
	return `
resource "capi_node_pool" "` + name + `" {
  cluster  = capi_cluster.test.ref
  name     = "` + name + `"
  replicas = 1
}
`
}

// testAccAdmin is an ObjectClient on the acceptance management cluster
// through its own kubeconfig, for the checks.
func testAccAdmin() (*capi.ObjectClient, error) {
	return capi.NewObjectClient(
		&capi.Cluster{Name: "acc", KubeconfigPath: testAccKubeconfig()},
		"terraform-provider-capi/acc",
	)
}

var testAccClusterGK = k8sschema.GroupKind{Group: clusterCoreGroup, Kind: "Cluster"}

// testAccTopologyPools checks that the Cluster's topology has exactly the
// named machine deployment entries.
func testAccTopologyPools(names ...string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		client, err := testAccAdmin()
		if err != nil {
			return err
		}
		obj, err := client.GetByGroupKind(
			context.Background(), testAccClusterGK, testAccNamespace, testAccV7Cluster,
		)
		if err != nil {
			return err
		}
		entries, _, err := unstructured.NestedSlice(
			obj.Object, "spec", "topology", "workers", "machineDeployments",
		)
		if err != nil {
			return err
		}
		var got []string
		for _, e := range entries {
			if m, ok := e.(map[string]any); ok {
				if n, ok := m["name"].(string); ok {
					got = append(got, n)
				}
			}
		}
		slices.Sort(got)
		want := slices.Sorted(slices.Values(names))
		if !slices.Equal(got, want) {
			return fmt.Errorf("topology entries = %v, want %v", got, want)
		}
		return nil
	}
}

// testAccClusterGone checks that the destroy finished: the Cluster is gone.
func testAccClusterGone(*terraform.State) error {
	client, err := testAccAdmin()
	if err != nil {
		return err
	}
	_, err = client.GetByGroupKind(
		context.Background(), testAccClusterGK, testAccNamespace, testAccV7Cluster,
	)
	switch {
	case errors.Is(err, capi.ErrObjectNotFound):
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf(
		"Cluster %s/%s still exists after destroy",
		testAccNamespace,
		testAccV7Cluster,
	)
}
