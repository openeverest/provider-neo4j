# Installation

## Requirements

- OpenEverest, at the version the [compatibility table](../README.md#compatibility) names for
  the provider release
- Kubernetes 1.34 or newer (required by the pinned Neo4j operator)
- cert-manager for the default TLS setup
- A default StorageClass, unless every Instance selects one explicitly

Each chart also names the OpenEverest it is built for, in the `openeverest.io/contract-version`
annotation of its `Chart.yaml`, which `make generate` writes. A Helm install on an OpenEverest
that does not serve that version fails, and a build applied any other way waits, unready,
until OpenEverest serves it; see [OpenEverest compatibility check](#openeverest-compatibility-check).

## Install

The provider chart bundles the Neo4j operator chart and the pinned operator CRDs. Install a
release from GHCR:

```bash
helm upgrade --install provider-neo4j \
  oci://ghcr.io/openeverest/charts/provider-neo4j \
  --namespace everest-system --create-namespace
```

Or from a checkout:

```bash
helm dependency build charts/provider-neo4j
helm upgrade --install provider-neo4j charts/provider-neo4j \
  --namespace everest-system --create-namespace
```

Every chart value is in [values.yaml](../charts/provider-neo4j/values.yaml).

### Upgrade to Neo4j operator 1.2

The 1.2 operator changes the TLS Secret mounts of existing Neo4j Pods once. If the
upgrade finds a TLS-enabled Neo4j managed by operator 1.1, the pre-upgrade hook stops
the Helm release by default. After arranging the required restart, approve that
one-time migration explicitly:

```yaml
operator:
  allowTLSMountMigrationRestart: true
```

The flag is only needed while upgrading an existing TLS workload from operator 1.1 to
1.2. Fresh installs and TLS-disabled workloads do not restart for this migration.

### Operator scope

The bundled Neo4j operator watches every namespace, which lets it read Secrets and bind RBAC
cluster-wide. To restrict it, list the namespaces where OpenEverest Instances run:

```yaml
operator:
  clusterWide: false
  watchNamespaces: [team-a, team-b]
```

An Instance in a namespace the operator does not watch gets no pods and no error. The upstream
controller never watches its own namespace, so do not create Instances in the release
namespace.

### OpenEverest compatibility check

With Helm or Flux, the install fails, before anything is applied, when the OpenEverest in the
cluster does not serve the OpenEverest the chart is built for, and the error names the
OpenEverest it needs. Argo CD, and any tool that applies pre-rendered manifests, renders the
chart without reading the cluster, so that check passes there. Whichever tool applies it, a
new build of the provider that the installed OpenEverest does not support stays running but
unready until OpenEverest does, with a Warning Event on the `Provider` that says why
(`kubectl describe provider neo4j`). Under the chart's default `RollingUpdate` strategy, the
previous build, if any, keeps serving meanwhile.

To install anyway, set `compatibility.acknowledge.coreVersion` to the OpenEverest version the
cluster runs, which the error also names. The chart writes it on the `Provider`, its
`BackupClass` and the presets as `openeverest.io/compatibility-acknowledged`, and the provider
reads it on its `Provider` at startup, so it lets a held build start too. It holds on that
release and on later ones that keep its contract, such as its patch releases, and expires with
the first OpenEverest release that changes the contract, which is checked again.

The chart sets no annotation for any tool itself: `openeverest.annotations` adds annotations
to the `Provider`, its `BackupClass` and the presets, such as
`argocd.argoproj.io/sync-wave: "-1"` to have Argo CD apply them before the provider's
`Deployment` and the bundled operator.

## Presets

The chart installs a `ClusterInstancePreset` per topology. `neo4j-standalone` (Community) is
enabled. `neo4j-cluster` needs Enterprise, whose license only you can accept, so it ships
disabled: enable it in your values and set `spec.parameters.licenseAcceptance`.

```yaml
presets:
  - name: standalone
    enabled: true
    spec: { ... }          # copy from the chart's values.yaml
  - name: cluster
    enabled: true
    spec:
      parameters:
        edition: enterprise
        licenseAcceptance: "yes"
      # ...rest copied from the chart's values.yaml
```

Helm replaces lists as a whole, so copy both entries when overriding `presets`.

## Upgrading the provider

A provider upgrade does not restart Neo4j on its own. When the new release would change the
Neo4j resource of an existing Instance, the provider keeps the resource as the previous release
left it and lists an `upgrade-to-<release>` action in the Instance's `status.pendingMaintenance`
(`RollingRestart` for a Cluster, `Downtime` for a Standalone). Approve it when it suits you:

```sh
kubectl patch instance <name> -n <namespace> --type=merge \
  -p '{"spec":{"maintenance":{"approved":"upgrade-to-<release>"}}}'
```

or let such changes apply by themselves with `spec.maintenance.autoApproveUpTo`. Edits made to
the Instance while the action is pending wait for the same approval. Instances the upgrade does
not change take the new release without an action.

Not covered: an upgrade of the bundled Neo4j operator that renders the pods differently, and
certificate renewals, after which the operator restarts the pods to load the new certificate.
See [Runbooks](runbooks.md#upgrades) for the whole procedure.
