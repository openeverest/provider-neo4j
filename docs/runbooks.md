# Runbooks

The commands use `kubectl` against the Instance's namespace (`-n <namespace>` omitted). To
run Cypher, use `cypher-shell` in a Neo4j pod, as the user in the connection Secret:

```sh
secret=$(kubectl get instance <name> -o jsonpath='{.status.connectionSecretRef.name}')
password=$(kubectl get secret "$secret" -o jsonpath='{.data.password}' | base64 -d)
pod=$(kubectl get pod -l core.openeverest.io/instance=<name> -o name | head -n 1)
kubectl exec -it "$pod" -- cypher-shell -a neo4j+ssc://localhost:7687 -u neo4j -p "$password" -d system
```

`neo4j+ssc` uses TLS without checking the certificate and routes writes to the cluster's
leader; use `neo4j://` on an Instance with TLS disabled.

## Password rotation

The password of user `neo4j` comes from the Secret in `spec.userSecretRef`
([Credentials](usage.md#credentials)).

1. Write the new password to the Secret:

   ```sh
   kubectl create secret generic graph-user --from-literal=NEO4J_AUTH='neo4j/<new password>' \
     --dry-run=client -o yaml | kubectl apply -f -
   ```

2. The provider sets the password in Neo4j. Until it succeeds the Instance is not Ready and the
   connection Secret keeps the old password, so clients keep working.
3. When the Instance is Ready again, the connection Secret has the new password. Roll it out
   to your clients.

If the Instance reports an error instead, Neo4j refused the password (for example, shorter
than 8 characters). The password must not contain `/`, start with `-` or be `neo4j`.

## Disaster recovery

Restores bring back user databases, not `system`: users other than `neo4j`, roles and
privileges are lost ([limitation](limitations.md#backup-and-restore)). Plan for it.

**Before a disaster**

1. Run Enterprise with scheduled backups to a `BackupStorage`
   ([Backup and restore](backup-restore.md)).
2. Keep the user Secret (`spec.userSecretRef`) and the `BackupStorage` credentials outside the
   cluster, for example in your secret manager.
3. Export the security model after each change to it, and keep the output with the backups:

   ```cypher
   SHOW USERS;
   SHOW ROLES WITH USERS;
   SHOW ALL PRIVILEGES AS COMMANDS;
   ```

**Recover**

1. On the new cluster, install OpenEverest and the provider, and recreate the user Secret, the
   credentials Secret and the `BackupStorage`.
2. If the `Backup` objects are gone with the old cluster, import them from the storage and pick
   the latest:

   ```yaml
   apiVersion: backup.openeverest.io/v1alpha1
   kind: BackupImport
   metadata:
     name: recover
   spec:
     classRef:
       name: neo4j-backup
     storageRef:
       name: <backup storage>
   ```

   An imported Backup holds one database; restore each database you need.
3. Create the Instance from the backup, with the same storage in `spec.backup.storages`:

   ```yaml
   spec:
     userSecretRef:
       name: graph-user
     backup:
       enabled: true
       classRef:
         name: neo4j-backup
       storages:
         - storageRef:
             name: <backup storage>
     dataSource:
       type: Backup
       backup:
         backupRef:
           name: <backup>
   ```

   For more databases, add a `Restore` per Backup once the Instance is Ready.
4. Recreate the security model on `system`: `CREATE ROLE` and `CREATE USER` for each role and
   user, then run the exported `GRANT`/`DENY` commands. Passwords are not exported: set new
   ones, or `SET PASSWORD CHANGE REQUIRED`.
5. Check the data and the access of each application user, then point clients at the new
   connection Secret.

## Secondary pool placement

Analytics and read servers host a database only if its topology asks for secondaries, and the
default `neo4j` database is created before they count
([limitation](limitations.md#topology-and-scaling)).

1. Check where databases run:

   ```cypher
   SHOW SERVERS YIELD name, hosting;
   SHOW DATABASES YIELD name, currentPrimariesCount, currentSecondariesCount;
   ```

2. Set each database's secondaries to the total of analytics and read members, for example 3
   primaries, 1 analytics and 1 read server:

   ```cypher
   ALTER DATABASE neo4j SET TOPOLOGY 3 PRIMARIES 2 SECONDARIES;
   ```

3. Repeat after adding members to a pool. On a scale-in the operator narrows the topology
   itself.

## Scaling

- **Vertical:** change `resources` of a component. The operator restarts its pods one at a
  time; a Standalone is down while its pod restarts. Limits are at least 500m CPU and 2Gi
  memory.
- **Storage:** raise `storage.size`. It cannot be decreased; the StorageClass must allow
  volume expansion. The Instance reports `StorageResizing` until it is done.
- **Primaries:** `spec.components.engine.replicas`, 3 or more in odd numbers. A cluster with one
  primary cannot grow, and one with several cannot shrink to one. To change between them,
  back up, create a new Instance with the target count from the backup
  ([Disaster recovery](#disaster-recovery), step 3), and move clients.
- **Analytics and read pools:** `spec.components.analytics.replicas` and
  `spec.components.read.replicas`, at least 1 each.
  After adding members, run [Secondary pool placement](#secondary-pool-placement).
- **Standalone to Cluster:** the topology cannot change. Create a Cluster from a backup of an
  Enterprise Standalone.

## Certificate rotation

cert-manager renews the certificates (`<name>-bolt-tls`, `<name>-https-tls` and, on a Cluster,
`<name>-cluster-tls`) before they expire. The operator then restarts the pods to load them,
without maintenance approval: a Cluster rolls its members, a Standalone is down during the
restart ([#31](https://github.com/openeverest/provider-neo4j/issues/31)).

To renew at a time you choose, before cert-manager does:

```sh
cmctl renew <name>-bolt-tls <name>-https-tls   # and <name>-cluster-tls on a Cluster
```

With `certificateSecretName`, replace the contents of that Secret; the operator restarts the
pods the same way. Keep the same CA, or clients that pinned `ca.crt` from the connection
Secret need the new one.

Changing `additionalNames` reissues the certificates and waits for approval of the
`tls-names-…` action in `status.pendingMaintenance` ([TLS](usage.md#tls)).

## Upgrades

**Provider.** Upgrade the chart ([Installation](installation.md#upgrading-the-provider)). For
each Instance whose Neo4j resource the release changes, the provider lists an
`upgrade-to-<release>` action and keeps the old configuration until you approve it:

```sh
kubectl get instance <name> -o jsonpath='{.status.pendingMaintenance}'
kubectl patch instance <name> --type=merge \
  -p '{"spec":{"maintenance":{"approved":"upgrade-to-<release>"}}}'
```

Or set `spec.maintenance.autoApproveUpTo` to `RollingRestart` (Clusters) or `Downtime` (also
Standalones) to apply such actions without approval.

**Neo4j.** Set `spec.version` to a newer [version](reference.md#versions). The operator rolls
the servers and the Instance reports `Upgrading` until it is done. Downgrades are refused, so
take a backup first and keep it until the new version has run for a while.
