# Backup and restore

Backups need Neo4j Enterprise and an S3-compatible `BackupStorage`. Every parameter, with its
default and constraints, is in the [reference](reference.md#backupclass-neo4j-backup-backups).

## Backups

`parameters` on a `Backup`, or on a schedule in `spec.backup.storages[].schedules[]`:

| Parameter | Backup | Schedule | Meaning |
|---|---|---|---|
| `databases` | yes | yes | Databases to back up. Default `["neo4j"]`. |
| `type` | yes | no | `Full` (default), `Auto` or `Incremental`. A schedule's cron always takes full backups. |
| `incrementalSchedule` | no | yes | Cron for incremental backups between the schedule's full backups. |
| `aggregate` | no | yes | Compact each chain into one full backup once the next full backup closes it. |
| `scratchSize` | yes | yes | Dedicated staging volume, for example `200Gi`. Set it for large databases. |

```yaml
schedules:
  - name: weekly
    enabled: true
    cron: "0 2 * * 0"                      # full backup on Sunday
    retention: {type: count, count: 4}     # keeps four chains
    parameters:
      incrementalSchedule: "0 2 * * 1-6"   # incrementals on the other days
      aggregate: true
```

Retention counts chains: a full backup together with its incrementals.

## Restores

`parameters` on a `Restore`:

| Parameter | Default | Meaning |
|---|---|---|
| `databases` | `["neo4j"]` | Databases to restore. |
| `overwrite` | `true` | Replace databases that already exist. Every Neo4j has `neo4j`, so `false` restores only databases the Instance does not have yet. |
| `forceOffline` | `false` | Stop a database before replacing it. Requires `overwrite`. |

A restore into a new Instance (`spec.dataSource`) always overwrites and forces offline: it
replaces the empty default database the new Instance starts with.

## Importing backups

A `BackupImport` lists a BackupStorage and creates a `Backup` for every Neo4j backup artifact
(`<database>-<time>.backup`) under its prefix, including ones written by another cluster or
by `neo4j-admin database backup`. Restore one like any other Backup, in place or as a new
Instance's `spec.dataSource`. The Instance must have the storage in `spec.backup.storages`,
because its servers read the artifact with that storage's credentials.

An imported Backup holds one database and restores into the database it was taken from; set
`parameters.databases` on the Restore to restore it under another name. The provider never
deletes imported artifacts.
