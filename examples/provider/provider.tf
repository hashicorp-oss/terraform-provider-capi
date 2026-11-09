# The provider block names no cluster: capi_cluster names its management
# cluster (or stands one up and pivots into it), and every other resource
# builds from a capi_cluster through `cluster = capi_cluster.<name>.ref`.
provider "capi" {}
