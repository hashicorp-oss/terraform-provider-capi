action "capi_resume" "prod" {
  config {
    cluster = capi_cluster.prod.ref
  }
}

resource "terraform_data" "maintenance" {
  lifecycle {
    action_trigger {
      events  = [after_create, after_update]
      actions = [action.capi_resume.prod]
    }
  }
}
