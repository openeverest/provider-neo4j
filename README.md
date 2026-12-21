# OpenEverest provider for Neo4j

> [!WARNING]
> Alpha. Schemas and defaults may change without an upgrade path. Use the release built for
> your OpenEverest version; see [Compatibility](#compatibility).

[![CI](https://github.com/openeverest/provider-neo4j/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/openeverest/provider-neo4j/actions/workflows/ci.yaml)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)

Runs [Neo4j](https://neo4j.com/) through
[OpenEverest](https://github.com/openeverest/openeverest), using the
[Neo4j Kubernetes Operator](https://github.com/neo4j-partners/neo4j-kubernetes-operator).
The provider translates OpenEverest `Instance`, `Backup`, and `Restore` resources into the
operator's `Neo4j`, `Neo4jBackup`, `Neo4jBackupSchedule`, and `Neo4jRestore` resources.

## Documentation

- [Overview, capabilities and licensing](docs/README.md)
- [Installation](docs/installation.md)
- [Usage](docs/usage.md)
- [Backup and restore](docs/backup-restore.md)
- [Runbooks](docs/runbooks.md)
- [Reference](docs/reference.md): every parameter, generated from [definition/](definition/)

Neo4j Enterprise is opt-in (`spec.parameters.edition: enterprise` and
`spec.parameters.licenseAcceptance`); Community is the default. Examples are in
[examples/](examples/).

## Compatibility

| provider-neo4j | OpenEverest | Neo4j Kubernetes Operator | Kubernetes |
|---|---|---|---|
| `0.2.x` | `2.0.0-alpha.2` | `1.2.x` | `1.34`+ |
| `0.1.x` | `2.0.0-alpha.1` | `1.2.x` | `1.34`+ |

Each row names the exact OpenEverest version: SemVer ranks `2.0.0-dev.N` above
`2.0.0-alpha.2`, so a range would also claim the developer previews, whose Instance status
this provider does not write.

## Quick start

```bash
helm upgrade --install provider-neo4j \
  oci://ghcr.io/openeverest/charts/provider-neo4j \
  --namespace everest-system --create-namespace
```

See [Installation](docs/installation.md) for requirements and options.

## Development

```bash
make generate
make test-unit
make helm-lint
```

Integration tests use Chainsaw. `make install-crds` installs the OpenEverest CRDs of the core
version pinned in `go.mod`; CI builds the OpenEverest controller from the same version:

```bash
make install-crds
make deploy-provider-ci
make test-integration            # every suite, or one of:
make test-integration-core       # standalone, cluster, exposure, admission webhook
make test-integration-presets    # the chart's ClusterInstancePresets
make test-integration-monitoring # spec.monitoring.sources.metrics.policy
```

The Neo4j operator is scaled to 0 in these suites: each writes the status the operator would
report, and asserts what the provider renders and reports.

The e2e-cluster suites run a real Neo4j through the operator and query it over Bolt:

```bash
make deploy-cert-manager
make deploy-provider-e2e
make test-e2e-cluster                 # every suite, or one of:
make test-e2e-cluster-standalone      # default TLS, version upgrade, LoadBalancer
make test-e2e-cluster-tls             # issuer, additionalNames maintenance, TLS rules
make test-e2e-cluster-backup-restore  # backup, in-place restore, seeding a new Instance
make test-e2e-cluster-backup-volume-snapshot  # Community snapshot backup, seeding a new Instance
make test-e2e-cluster-cluster         # three primaries, adding a read pool, primary-count rules
make test-e2e-cluster-credentials     # changing the password in the user Secret
make test-e2e-cluster-upgrade         # provider upgrade waits for maintenance approval
```

The backup and cluster suites run Neo4j Enterprise under its evaluation license
(`licenseAcceptance: eval`). The volume snapshot suite runs Community and first installs
csi-driver-host-path and the snapshot-controller (`make install-csi-snapshots`), because the
volume must be on a CSI driver that takes snapshots.

`make generate` also writes [docs/reference.md](docs/reference.md) from the doc comments of the
types in [definition/](definition/) (`hack/reference-docs`); it fails if a field has no
description. Run `make verify` before committing generated files. It also fails when the chart
is not stamped with the OpenEverest the provider is built against, which `make generate` writes
from the core `go.mod` requires. The pinned Neo4j operator is `v1.2.0`;
CRDs in `charts/provider-neo4j/crds/` are copied from that version by `make generate`.

Dependabot proposes new operator releases by bumping the subchart in `Chart.yaml`. It cannot
bump the `replace` directive that pins the operator's API module in `go.mod`, so finish its PR
by hand: set the same version there, run `go mod tidy` and `make generate`, and commit. The
chart's pre-upgrade hook applies the regenerated CRDs because Helm does not upgrade CRDs from a
chart's `crds/` directory.

To release `X.Y.Z`, run `make bump VERSION=X.Y.Z`, which sets `version` and `appVersion` in
`Chart.yaml` and regenerates the files stamped with the release, commit the result through a
PR, and once it merges tag `vX.Y.Z` on that commit. A pre-release such as `X.Y.Z-rc1` needs its
own bump commit. The image build and the release workflow fail when the tagged commit is not
stamped with the tag's version, and the release also fails when the
[compatibility table](#compatibility) has no row for the `X.Y.x` series.

## License

Apache License 2.0. See [LICENSE](LICENSE). Neo4j Community and Enterprise images retain
their respective upstream licenses.
