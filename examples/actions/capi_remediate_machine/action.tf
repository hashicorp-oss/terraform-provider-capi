# Have the MachineHealthCheck replace one machine now.
action "capi_remediate_machine" "worker" {
  config {
    cluster = capi_cluster.prod.ref
    machine = "prod-workers-7c9f4-xk2pq"
  }
}
