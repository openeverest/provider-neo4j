# Known limitations

Each item links to the issue that tracks it. Items marked *upstream* need a change in the
[Neo4j Kubernetes Operator](https://github.com/neo4j-partners/neo4j-kubernetes-operator).

## Editions

- Community has no Cluster topology, no backups and no Prometheus metrics
  ([#45](https://github.com/openeverest/provider-neo4j/issues/45),
  [#69](https://github.com/openeverest/provider-neo4j/issues/69)).
- Plugin licenses (GDS Enterprise, Bloom) and APOC configuration are not managed
  ([#65](https://github.com/openeverest/provider-neo4j/issues/65)).

## Topology and scaling

- The topology (Standalone or Cluster) cannot change after creation.
- A Standalone has exactly one server.
- A Cluster created with one primary cannot grow to more, and one with several primaries
  cannot shrink to one. Restore a backup into a new Instance instead; see
  [Runbooks](runbooks.md#scaling).
- Analytics and read pools do not host the default `neo4j` database until you set its
  topology, and secondary copies can land on primaries (*upstream*)
  ([#19](https://github.com/openeverest/provider-neo4j/issues/19),
  [#49](https://github.com/openeverest/provider-neo4j/issues/49)). See
  [Runbooks](runbooks.md#secondary-pool-placement).
- Disk size cannot be decreased.

## Backup and restore

- No point-in-time recovery (*upstream*)
  ([#43](https://github.com/openeverest/provider-neo4j/issues/43)).
- A restore brings back user databases only: users, roles and privileges stored in `system` are
  not restored (*upstream*) ([#44](https://github.com/openeverest/provider-neo4j/issues/44)).
  See [Runbooks](runbooks.md#disaster-recovery).
- Backups go to S3-compatible storage with access keys only: no GCS or Azure Blob Storage, no
  workload identity, no private CA, and one backup storage per Instance
  ([#41](https://github.com/openeverest/provider-neo4j/issues/41),
  [#42](https://github.com/openeverest/provider-neo4j/issues/42),
  [#46](https://github.com/openeverest/provider-neo4j/issues/46),
  [#47](https://github.com/openeverest/provider-neo4j/issues/47)).

## Lifecycle

- Deleting an Instance leaves its PersistentVolumeClaims. A new Instance with the same name in
  the same namespace mounts them and starts with the old data and the old `system` database
  ([#27](https://github.com/openeverest/provider-neo4j/issues/27)). Delete the PVCs yourself
  before reusing a name.
- Some changes pass OpenEverest admission but are refused by the operator, which leaves the
  Instance failing to sync: changing the storage class, Community with the `gds` or `bloom`
  plugin, and version downgrades
  ([#28](https://github.com/openeverest/provider-neo4j/issues/28)).
- Certificate renewal restarts every Neo4j pod without maintenance approval; a Standalone is
  down during the restart (*upstream*)
  ([#31](https://github.com/openeverest/provider-neo4j/issues/31)). See
  [Runbooks](runbooks.md#certificate-rotation).
- A provider upgrade is gated by maintenance approval, but an upgrade of the bundled operator
  that renders the pods differently is not
  ([#38](https://github.com/openeverest/provider-neo4j/issues/38)).

## Access and security

- One admin user, `neo4j`, whose name cannot change. Other users and roles are managed in
  Neo4j, not from OpenEverest
  ([#66](https://github.com/openeverest/provider-neo4j/issues/66)).
- No LDAP or SSO ([#56](https://github.com/openeverest/provider-neo4j/issues/56)).
- A `LoadBalancer` without source ranges is open to `0.0.0.0/0`, and the UI does not edit
  source ranges yet ([#35](https://github.com/openeverest/provider-neo4j/issues/35)).
- No Ingress for Neo4j Browser
  ([#67](https://github.com/openeverest/provider-neo4j/issues/67)).
- The bundled operator watches every namespace by default, with cluster-wide Secret access
  and RBAC ([#52](https://github.com/openeverest/provider-neo4j/issues/52)). See
  [Installation](installation.md#operator-scope).
- No NetworkPolicy for Neo4j pods
  ([#55](https://github.com/openeverest/provider-neo4j/issues/55)).
- No image pull secrets, and plugin installation is untested without internet access
  ([#54](https://github.com/openeverest/provider-neo4j/issues/54)).
- Neo4j pods are not verified under the restricted Pod Security Standard
  ([#53](https://github.com/openeverest/provider-neo4j/issues/53)).
- The UI does not edit TLS `additionalNames`.

## Observability

- No query, security or persistent logs
  ([#68](https://github.com/openeverest/provider-neo4j/issues/68)).
