# The talos example's v7 schema stub

`schema_stub.go` is a provider binary with the v7 schema the talos example
(`examples/talos-tinkerbell-cluster`) is written against, and nothing else:
`capi_cluster`, `capi_node_pool`, and the ephemeral `capi_kubeconfig` and
`capi_cluster_secret`. Every operation is a no-op, and it cannot import. It
exists so that `terraform validate`, `terraform test` (mock providers take
their schema from the real binary) and a plan of the example's configuration
run before v7 is built. The attributes are the ones the example uses, as
`docs/superpowers/specs/2026-12-03-talos-example-v7-plan.md` lists them, not a
design: build step 4 decides the real schema, and this directory goes once it
exists.

The file is tagged `//go:build ignore`, so `go build ./...`, the tests and lint
never see it. Build it from the repository root into a directory of its own,
never `~/go/bin`:

```sh
go build -o "$STUB/bin/terraform-provider-capi" ./docs/superpowers/proofs/talos-example-v7/schema_stub.go

cat > "$STUB/dev.tfrc" <<EOF
provider_installation {
  dev_overrides {
    "hashicorp-oss/capi" = "$STUB/bin"
  }
  direct {}
}
EOF
```

Then, in a copy of the example (or the example itself; `init` writes only the
gitignored `.terraform`):

```sh
export TF_CLI_CONFIG_FILE="$STUB/dev.tfrc"
terraform init -backend=false
terraform validate
terraform test                                   # 26 runs
terraform plan -refresh=false -var import_existing=false   # the stub cannot import
```

`modules/cluster-credentials` has ephemeral outputs, so it validates only
through a root that calls it with a `capi_cluster`'s `ref`.
