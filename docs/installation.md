# Installation

## Requirements

- OpenEverest, at the version the [compatibility table](../README.md#compatibility) names for
  the provider release
- Kubernetes 1.34 or newer (required by the pinned Neo4j operator)
- cert-manager for the default TLS setup
- A default StorageClass, unless every Instance selects one explicitly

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
