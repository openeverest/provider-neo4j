# provider-neo4j documentation

The provider runs [Neo4j](https://neo4j.com/) through
[OpenEverest](https://github.com/openeverest/openeverest), using the
[Neo4j Kubernetes Operator](https://github.com/neo4j-partners/neo4j-kubernetes-operator).
It translates OpenEverest `Instance`, `Backup` and `Restore` resources into the operator's
`Neo4j`, `Neo4jBackup`, `Neo4jBackupSchedule` and `Neo4jRestore` resources.

- [Installation](installation.md): requirements, installing and upgrading the provider, presets
- [Usage](usage.md): Standalone and Cluster instances, scaling, access, configuration,
  credentials, TLS and status
- [Backup and restore](backup-restore.md): backups, schedules, restores and importing backups
- [Runbooks](runbooks.md): password rotation, disaster recovery, secondary pool placement,
  scaling, certificate rotation and upgrades
- [Known limitations](limitations.md)
- [Reference](reference.md): every parameter, generated from [definition/](../definition/)

## Capabilities

| Capability | Community | Enterprise |
|---|---|---|
| Standalone | Yes | Yes |
| Cluster, with primary, analytics and read pools | No | Yes |
| Horizontal and vertical scaling | Vertical | Yes, within the operator's supported transitions |
| Storage expansion | Yes | Yes |
| TLS: provider-managed CA, your cert-manager issuer or a certificate Secret | Yes | Yes |
| Prometheus metrics | No | Yes |
| On-demand and scheduled backups to S3-compatible storage | No | Yes |
| Restore, in place or into a new Instance | Untested | Yes; no point-in-time recovery |
| Backup import | Untested | Yes |

## Editions and licensing

Community is the default edition. Enterprise is opt-in: set `spec.parameters.edition:
enterprise` and accept the license with `spec.parameters.licenseAcceptance`:

- `"yes"`: you hold a commercial Neo4j Enterprise license;
- `eval`: the Neo4j evaluation license, for evaluation only.

OpenEverest never supplies or bypasses a commercial Neo4j license. Community rejects the
Cluster topology, backups and Prometheus metrics. The provider is Apache 2.0; the Neo4j
Community and Enterprise images keep their upstream licenses.
