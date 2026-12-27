# Contributing to terraform-provider-virtax

Thanks for looking at the provider. This document covers building and
testing it, and the conventions its docs follow.

## Prerequisites

- Go (the version in [`go.mod`](go.mod); see go.mod's toolchain line if it
  has one)
- [Terraform](https://developer.hashicorp.com/terraform/downloads) 1.5+ for
  examples and any live testing
- A reachable virtax cluster for anything beyond unit tests. For live runs
  you also need `vx` (the cluster CLI) to make an API key.

## Build and test

```sh
go build ./...
go vet ./...
go test ./... -count=1 -race
gofmt -l .   # expect no output
```

Unit tests need no cluster and no credentials; CI runs exactly these steps on
every push and pull request.

## Acceptance tests need a cluster

The live acceptance suite
([`scripts/acceptance.sh`](scripts/acceptance.sh)) applies real resources
against a cluster you provide. It is run manually, not on every push:

```sh
export VIRTAX_API=...        # as `vx` takes it
export VIRTAX_API_KEY=...    # `vx key create`
./scripts/acceptance.sh
```

It creates and destroys real machines, disks, points, and the rest, and ends
by checking the cluster's inventories are empty again. Run it against a
cluster you are allowed to wipe.

### Trying a change with Terraform directly

Build the provider and point Terraform at your build with `dev_overrides`
(no `terraform init` needed):

```sh
go build -o terraform-provider-virtax .
cat > /tmp/dev.tfrc <<'TF'
provider_installation {
  dev_overrides {
    "munirlv1/virtax" = "/absolute/path/to/terraform-provider-virtax"
  }
  direct {}
}
TF
export TF_CLI_CONFIG_FILE=/tmp/dev.tfrc
cd examples/demo && terraform apply
```

## Regenerating gRPC clients

`internal/gen/` is committed, so this is only needed after a change under
`proto/`:

```sh
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
./scripts/gen-proto.sh
```

The protos are vendored from the Apache-2.0 edge of
[boxd-sh/virtax](https://github.com/boxd-sh/virtax); keep `proto/NOTICE`
accurate if you refresh them.

## Documentation conventions

The Registry serves everything under `docs/`:

- `docs/index.md` — provider page: description, example usage, the provider
  schema.
- `docs/resources/<name>.md` and `docs/data-sources/<name>.md` — one page per
  resource or data source, named after the resource's suffix (e.g.
  `machine.md` for `virtax_machine`).
- `docs/guides/` — longer-form guides.

Every page carries YAML frontmatter with `page_title` and `description`,
plus a `subcategory` grouping pages in the Registry navigation (Machines,
Networking, Storage, Secrets, Access; guides use Guides). Resource and data
source pages have an `Example Usage` section and a `Schema` section, and
resource pages document their import id format in an `Import` section.

Keep the docs pages and the schema descriptions in `internal/provider/` in
sync: the schema descriptions are the source for what an attribute does, and
the docs pages repeat them. If you change a schema, change the matching page
in the same commit.

## Pull requests

- One behaviour change per pull request, with the docs updated in the same
  change.
- New behaviour needs a test: unit tests for state mapping and validation,
  or a new scenario in the acceptance suite if it needs a cluster.
- Update [`CHANGELOG.md`](CHANGELOG.md) under an "Unreleased" heading.
- CI must be green: gofmt, build, vet, unit tests.

## Issues

Open a bug report or feature request with the templates under
[`.github/ISSUE_TEMPLATE/`](.github/ISSUE_TEMPLATE/). For bugs, include the
provider version (`terraform version`, the `munirlv1/virtax` version), the
virtax cluster version, and the relevant part of the Terraform plan or apply
output — without API keys or secret values.
