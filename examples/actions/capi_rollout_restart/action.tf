# Replace every machine of a node group, for an image rebuild the template
# does not capture.
action "capi_rollout_restart" "workers" {
  config {
    cluster = capi_cluster.prod.ref
    kind    = "MachineDeployment"
    name    = capi_machine_deployment.workers.object_name
  }
}

resource "terraform_data" "image" {
  input = var.image_digest
  lifecycle {
    action_trigger {
      events  = [after_update]
      actions = [action.capi_rollout_restart.workers]
    }
  }
}
