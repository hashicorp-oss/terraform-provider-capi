# A cluster outside this configuration, through a hand-written reference.
data "capi_cluster" "prod" {
  cluster = {
    name       = "prod"
    namespace  = "capi"
    connection = { kubernetes = { config_path = "~/.kube/config", config_context = "mgmt" } }
  }
}

output "endpoint" {
  value = data.capi_cluster.prod.endpoint
}
