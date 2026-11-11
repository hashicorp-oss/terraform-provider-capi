// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"strconv"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestAccNodeGroupAndHealthCheck builds a node group and a health check on
// a docker/kubeadm cluster (the acceptance workflow's kind + CAPD
// management cluster), then imports each by ID and by identity.
func TestAccNodeGroupAndHealthCheck(t *testing.T) {
	t.Setenv("CLUSTER_TOPOLOGY", "true")
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccDependentsConfig("acc-dependents"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(
						"capi_machine_deployment.workers",
						"name",
						"workers",
					),
					resource.TestCheckResourceAttr(
						"capi_machine_deployment.workers",
						"replicas",
						"1",
					),
					resource.TestCheckResourceAttrSet(
						"capi_machine_deployment.workers",
						"manifest",
					),
					resource.TestCheckResourceAttr(
						"capi_machine_health_check.workers",
						"machine_deployment",
						"workers",
					),
					resource.TestCheckResourceAttrSet(
						"capi_machine_health_check.workers",
						"manifest",
					),
				),
			},
			{
				ResourceName:      "capi_machine_deployment.workers",
				ImportState:       true,
				ImportStateId:     "default/acc-dependents/workers",
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					"cluster", "wait", "status", "conditions", "last_operation", "manifest",
				},
			},
			{
				ResourceName:    "capi_machine_deployment.workers",
				ImportState:     true,
				ImportStateKind: resource.ImportBlockWithResourceIdentity,
			},
			{
				ResourceName:      "capi_machine_health_check.workers",
				ImportState:       true,
				ImportStateId:     "default/workers",
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					"cluster", "wait", "status", "conditions", "last_operation", "manifest",
				},
			},
			{
				ResourceName:    "capi_machine_health_check.workers",
				ImportState:     true,
				ImportStateKind: resource.ImportBlockWithResourceIdentity,
			},
		},
	})
}

// testAccDependentsConfig is the acceptance cluster with one direct-mode
// node group on its docker/kubeadm providers and a health check on it.
func testAccDependentsConfig(name string) string {
	return testAccClusterResourceConfig(name) + `
resource "capi_machine_deployment" "workers" {
  cluster  = capi_cluster.test.ref
  name     = "workers"
  replicas = 1

  infrastructure = { provider = "docker", spec = {} }
  bootstrap      = { provider = "kubeadm", spec = {} }

  wait = { conditions = [] }
}

resource "capi_machine_health_check" "workers" {
  cluster            = capi_cluster.test.ref
  name               = "workers"
  machine_deployment = capi_machine_deployment.workers.name

  node_startup_timeout = "10m"
  unhealthy_node_conditions = [
    { type = "Ready", status = "Unknown", timeout = "5m" },
    { type = "Ready", status = "False", timeout = "5m" },
  ]
}
` + "\n# " + strconv.Quote(name) + "\n"
}
