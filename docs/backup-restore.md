# Backup and restore

A standalone Instance backs up in one of two ways:

- **Online backups** to an S3-compatible `BackupStorage`, through the operator. They need
  Neo4j Enterprise. Every parameter, with its default and constraints, is in the
  [reference](reference.md#backupclass-neo4j-backup-backups).
- **Volume snapshots**: a CSI `VolumeSnapshot` of the data volume. They work on Community and
  Enterprise; see [Volume snapshots](#volume-snapshots).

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

## Volume snapshots

The operator backs up only Enterprise. On Community, and on any standalone whose storage class
has a CSI driver that takes snapshots, the provider backs up the data volume as a
`VolumeSnapshot` instead. Enable it on the Instance:

```yaml
spec:
  topology:
    type: standalone
  backup:
    enabled: true
    classRef:
      name: neo4j-backup
    volumeSnapshot:
      className: csi-snapclass   # optional; the cluster's default VolumeSnapshotClass otherwise
  components:
    engine:
      storage:
        storageClass: csi-sc     # a CSI driver that supports snapshots
```

and take a backup with a `Backup` that has `spec.volumeSnapshot: {}` in place of a
`storageRef`. Community cannot list `storages`: online backup is Enterprise only.

How a snapshot is taken:

1. The provider asks Neo4j to checkpoint the `neo4j` database (`CALL db.checkpoint()`), so
   recovery from the snapshot replays little of the transaction log. A failed checkpoint does
   not stop the backup.
2. It creates a `VolumeSnapshot` of `data-<instance>-server-0`, named after the Backup. The
   database keeps serving.
3. The Backup succeeds once the snapshot is `readyToUse`.

The snapshot is crash-consistent: what a power cut at that moment would leave on disk. Neo4j
recovers such a store from its transaction log on start, like after a crash.

The snapshot does not belong to the Instance and outlives it. Deleting the Backup deletes the
snapshot under `deletionPolicy: Delete`, and keeps it under `Retain`.

### Restoring a snapshot

A snapshot restores only into a new Instance, through `spec.dataSource`. Volumes cannot be
swapped under a running Neo4j, so a `Restore` of a snapshot into an existing Instance fails.

```yaml
spec:
  dataSource:
    type: Backup
    backup:
      backupRef:
        name: nightly-snap
```

The provider creates the new Instance's data volume from the snapshot before Neo4j starts,
at least as large as the snapshot. A short Job then removes the source's `system` database,
server id and initial password from the volume. The new Instance therefore starts with its own
credentials and server identity, and with the source's `neo4j` database. Only `neo4j` is
restored: the new `system` database does not know other databases. The snapshot must be in
the new Instance's namespace and on a storage class of the same CSI driver.

### Scheduled snapshots

The operator does not schedule volume snapshots, so the provider does. List the schedules
under `volumeSnapshot`:

```yaml
spec:
  backup:
    volumeSnapshot:
      schedules:
        - name: hourly
          enabled: true
          cron: "0 * * * *"
          retention:
            type: count      # keep the 24 newest successful snapshots
            count: 24
        - name: weekly
          enabled: true
          cron: "CRON_TZ=Europe/Berlin 0 3 * * 0"
          retention:
            type: time       # keep four weeks: Nd, Nw (7 days) or Nm (30 days)
            duration: 4w
```

- `cron` takes five fields (or `@daily` and the like) in UTC, unless it starts with
  `CRON_TZ=<zone>`.
- Each run is a `Backup` named `<instance>-<schedule>-<YYYYMMDDHHMM>` (UTC fire time), with
  `spec.scheduleName` set and `deletionPolicy: Delete`. Delete it, or change its policy to
  `Retain`, like any other Backup.
- A run is skipped while the schedule's previous Backup has not finished.
- Runs missed while the provider was down, the Instance was stopped or the schedule was
  disabled are not all made up: one run is taken as soon as possible. A new schedule starts at
  its next fire time.
- Retention deletes the schedule's finished Backups, and their snapshots, past the count or
  the window. Only successful Backups count towards it, failed runs are kept while they are
  newer than the oldest kept success, and the newest successful Backup is always kept.
  Without `retention`, every snapshot is kept.
