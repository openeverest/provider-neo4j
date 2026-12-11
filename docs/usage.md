# Usage

## Instances

Community Standalone:

```yaml
apiVersion: core.openeverest.io/v1alpha1
kind: Instance
metadata:
  name: graph
spec:
  providerRef:
    name: neo4j
  topology:
    type: standalone
  version: "2026.10.2"
  components:
    engine:
      replicas: 1
      resources:
        limits:
          cpu: "1"
          memory: 2Gi
      storage:
        size: 10Gi
```

Enterprise Cluster:

```yaml
apiVersion: core.openeverest.io/v1alpha1
kind: Instance
metadata:
  name: graph-cluster
spec:
  providerRef:
    name: neo4j
  topology:
    type: cluster
  version: "2026.10.2"
  parameters:
    edition: enterprise
    licenseAcceptance: "yes"
  components:
    engine:
      replicas: 3
      resources:
        limits:
          cpu: "1"
          memory: 2Gi
      storage:
        size: 10Gi
    analytics:
      replicas: 1
```

## Secondary pools

Analytics and read servers host only the databases whose topology asks for secondaries. The
Neo4j operator does not widen the topology of an existing database, so the default `neo4j`
database stays on the primaries. Place it on the pools yourself, with the total of analytics
and read members as the secondaries:

```cypher
// on the system database, for 3 primaries, 1 analytics and 1 read server
ALTER DATABASE neo4j SET TOPOLOGY 3 PRIMARIES 2 SECONDARIES
```

Run it again after adding members to a pool; on a scale-in, the operator narrows the topology
itself. Databases you create later get the pools by default.

On a host that supports select items in UI Generator lists, go to **Secondary pools → Analytics →
Analytics plugins**. Add one entry per plugin: **APOC**, **Graph Data Science** or **Bloom**.
For example, selecting Graph Data Science writes `spec.components.analytics.parameters.plugins: [gds]`.
These plugins are installed on analytics members, not on primaries or the read pool. Selecting a
plugin does not supply a commercial license.

## Scaling primaries

`spec.components.engine.replicas` scales the primaries between three and more, in odd
numbers. A cluster created with one primary keeps one: the operator cannot grow its system
database to several primaries, nor shrink a multi-primary one to a single primary, so
admission refuses both. To move between them, create a new Instance with the target count
and restore a backup into it.

## High availability

A Cluster gets two defaults:

- a PodDisruptionBudget that lets a node drain take one member at a time, across all pools;
- a preference to run each member of a pool on its own node (soft pod anti-affinity).
  `spec.components.engine.schedulingPolicy.affinity` replaces it.

The preference is part of the pod template, so adding it restarts every member. A cluster
created by provider 0.1.0 gets it with the `upgrade-to-<release>` maintenance action (see
[Upgrading the provider](installation.md#upgrading-the-provider)) and keeps running without it until you approve.

## External access

`spec.components.engine.service.serviceType` exposes Bolt, HTTP and HTTPS through a
`ClusterIP` (default), `NodePort` or `LoadBalancer` Service:

```yaml
components:
  engine:
    service:
      serviceType: LoadBalancer
      loadBalancerService:
        sourceRanges: ["203.0.113.0/24"]
```

A LoadBalancer without `sourceRanges` is open to `0.0.0.0/0`: the Neo4j operator requires
source ranges, and OpenEverest treats unset ranges as unrestricted. Set them for anything
reachable from the internet; the UI does not offer the field yet.

## Configuration

`neo4j.conf` settings are a map under the engine's parameters. The UI has no editor for it;
set it in the Instance:

```yaml
components:
  engine:
    parameters:
      configuration:
        db.tx_log.rotation.retention_policy: "2 days"
```

The UI takes CPU in cores, fractions included (`0.5`), and memory and disk in Gi, and writes
them as Kubernetes quantity strings; a value it did not change keeps its stored form (for
example `2048Mi`). Disk size cannot be decreased.

## Credentials

Without `spec.userSecretRef`, the Neo4j operator generates the password of user `neo4j`. To
choose it, reference a Secret with `NEO4J_AUTH` set to `neo4j/<password>`:

```bash
kubectl create secret generic graph-user --from-literal=NEO4J_AUTH='neo4j/a-strong-password'
kubectl label secret graph-user openeverest.io/provider=neo4j openeverest.io/definition=user
```

```yaml
spec:
  userSecretRef:
    name: graph-user
```

To change the password, update the Secret. Once Neo4j runs, the provider sets the new password
in Neo4j (`ALTER CURRENT USER SET PASSWORD`). Until it succeeds, the Instance is not Ready and
the connection Secret keeps the old password, so clients keep working. If Neo4j refuses the
password, for example because it is shorter than 8 characters, the Instance reports the error.

The Neo4j image reads `NEO4J_AUTH` on every start and only sets a password for user `neo4j`,
so the user cannot change, and the password must not contain `/`, start with `-` or be
`neo4j`.

## TLS

TLS is set instance-wide under `spec.parameters.tls`, in the shape every OpenEverest provider
shares:

```yaml
spec:
  parameters:
    tls:
      mode: requireTLS                 # requireTLS (default) | disabled
      issuer:                          # a cert-manager issuer, or ...
        name: company-ca
        kind: ClusterIssuer            # Issuer (default) | ClusterIssuer
      # certificateSecretName: graph-tls  # ... a Secret with tls.crt, tls.key and ca.crt
      additionalNames:                 # DNS names clients use, besides the in-cluster ones
        - graph.company.com
```

| Field | Neo4j operator |
|---|---|
| `mode: requireTLS` | `trust.enabled`; Bolt (`server.bolt.tls_level=REQUIRED`), HTTPS and, on a Cluster, member traffic use TLS |
| `mode: disabled` | `trust.enabled: false`; Standalone only, for evaluation |
| `issuer` | `trust.certManager.issuerRef` |
| `certificateSecretName` | `trust.certificates.{bolt,https,cluster}` key and certificate references |
| `additionalNames` | `trust.certManager.dnsNames` (Bolt and HTTPS certificates) |

The certificates come from, in order of precedence:

1. `certificateSecretName`: a Secret in the instance namespace with `tls.crt`, `tls.key` and
   `ca.crt`, labelled `neo4j.com/mountable=true`. Its certificate must cover the client Service
   (`<name>.<namespace>.svc.cluster.local`) and, on a Cluster, the member Services.
2. `issuer`: a cert-manager `Issuer` or `ClusterIssuer` that writes its CA to `ca.crt`, as the CA
   and Vault issuers do. Only the `cert-manager.io` group works: the Neo4j operator's
   `issuerRef` has no group, so external issuers (AWS PCA, Google CAS) are rejected.
3. Otherwise the provider creates a CA for the instance through cert-manager.

Rules:

- `preferTLS` is not offered: the Neo4j operator always sets `server.bolt.tls_level=REQUIRED`
  once Bolt has a certificate.
- TLS can be turned on later on a Standalone, never off. Turning it on restarts the pod right
  away. The certificate source can't change while TLS is on.
- `additionalNames` are DNS names (wildcards allowed, no IPs) and can't be combined with
  `certificateSecretName`, whose certificate carries its own names. Changing them on a running
  instance reissues the certificates and restarts the pods, so it waits for maintenance
  approval: the Instance lists a `tls-names-…` action in `status.pendingMaintenance`; copy its
  token to `spec.maintenance.approved`. The UI doesn't edit `additionalNames` yet.
- The connection Secret's `ca.crt` is the CA of the Bolt certificate.

### Bring your own CA

Give cert-manager your company CA and point the instance at it:

```sh
kubectl -n cert-manager create secret tls company-ca --cert=ca.crt --key=ca.key
```

```yaml
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: company-ca
spec:
  ca:
    secretName: company-ca
---
apiVersion: core.openeverest.io/v1alpha1
kind: Instance
metadata:
  name: graph
spec:
  providerRef:
    name: neo4j
  topology:
    type: standalone
  version: "2026.10.2"
  parameters:
    tls:
      issuer:
        name: company-ca
        kind: ClusterIssuer
      additionalNames: [graph.company.com]
  components:
    engine:
      replicas: 1
      service:
        serviceType: LoadBalancer
      storage:
        size: 10Gi
```

Point `graph.company.com` at the LoadBalancer address; clients that trust the company CA connect
with full verification (`neo4j+s://graph.company.com:7687`).

### Migrating from provider 0.x TLS settings

`mode: enabled` is replaced by `requireTLS` (the same behaviour). `issuer` and
`certificateSecretName` keep their meaning. An Instance that still sets `mode: enabled` goes
`ValidationFailed` after the upgrade (`spec.parameters.tls.mode: Unsupported value: "enabled"`);
its Neo4j keeps running unchanged until you migrate it:

```sh
kubectl patch instance <name> -n <namespace> --type=merge \
  -p '{"spec":{"parameters":{"tls":{"mode":"requireTLS"}}}}'
```

Instances that never set `mode` are unaffected.

## Status

The provider reports what it observes and OpenEverest derives the Instance's phase
(`Pending`, `Provisioned`, `Terminating`) and conditions from it:

| Fact | How the provider determines it |
|---|---|
| Converged (`Ready`) | The operator reports `Ready` for the latest generation, runs `spec.version`, has no upgrade in flight, and every StatefulSet has rolled out. |
| `Available` | Standalone: the server pod is ready. Cluster: the cluster is formed and a majority of primaries is ready. Unavailable during a restore or offline maintenance. |
| `Upgrading` | The operator's rolling upgrade is in flight (`status.upgrade`). |
| `StorageResizing` | The operator reports `StorageReady` with reason `StorageResizing`. |
| `Restoring` | A `Restore` targeting the Instance, or the data-source seed, is running. |
| Problems | The operator's `Error` condition (version refusals and storage template drift are terminal), failed TLS, storage, plugin or cluster-formation conditions, a failed upgrade, servers lost after being ready, and `spec.maintenance.offlineMode` set outside OpenEverest (terminal). |

The provider labels each pool's pods with the OpenEverest Instance and component labels, so
`Instance.status.components` reports ready and desired pods per component, and metrics
endpoints select pods by component.

Once the Instance is available or converged, the provider writes connection details to the
Secret referenced by `Instance.status.connectionSecretRef`. Its `ca.crt` entry is the CA for
the Bolt certificate, whichever source issued it.

See [examples/](../examples/) for complete Instances, and the [reference](reference.md) for every
parameter.
