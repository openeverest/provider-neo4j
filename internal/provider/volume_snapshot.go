package provider

import (
	"context"
	"fmt"
	"strconv"
	"time"

	neo4jv1 "github.com/neo4j/neo4j-kubernetes-operator/src/api/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	backupv1alpha1 "github.com/openeverest/openeverest/v2/api/backup/v1alpha1"
	commonv1alpha1 "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-neo4j/internal/common"
)

// Volume snapshot backups take a CSI VolumeSnapshot of the standalone
// server's data volume. Neo4j keeps its stores and transaction logs on that
// one volume, so a single snapshot is crash-consistent: Neo4j recovers it on
// start like after a power loss. They work on Community, which has no online
// backup, and need no backup storage.

const (
	volumeSnapshotGroup   = "snapshot.storage.k8s.io"
	volumeSnapshotVersion = "v1"
	volumeSnapshotKind    = "VolumeSnapshot"

	// snapshotBackupAnnotation names the Backup a VolumeSnapshot was taken
	// for; only such snapshots are deleted with their Backup.
	snapshotBackupAnnotation = "neo4j.providers.openeverest.io/backup"
	// seedBackupAnnotation names the Backup a data volume was created from.
	seedBackupAnnotation = "neo4j.providers.openeverest.io/seeded-from-backup"
	// seedPreparedAnnotation marks a seeded data volume ready for Neo4j to
	// start on: its system database has been removed.
	seedPreparedAnnotation = "neo4j.providers.openeverest.io/seed-prepared"

	seedRecheck   = 10 * time.Second
	seedHeldAgain = time.Minute

	neo4jUID = int64(7474)
)

var volumeSnapshotGVK = schema.GroupVersionKind{
	Group: volumeSnapshotGroup, Version: volumeSnapshotVersion, Kind: volumeSnapshotKind,
}

var volumeSnapshotClassGVK = schema.GroupVersionKind{
	Group: volumeSnapshotGroup, Version: volumeSnapshotVersion, Kind: "VolumeSnapshotClass",
}

// dataPVCName is the claim the operator's StatefulSet gives the standalone
// server: <claim template>-<StatefulSet>-<ordinal>.
func dataPVCName(instance string) string { return "data-" + instance + "-server-0" }

// dataPVCLabels are the labels the operator puts on the data volumes it
// creates, so a pre-created volume is handled like one of them.
func dataPVCLabels(instance string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       "neo4j",
		"app.kubernetes.io/instance":   instance,
		"app.kubernetes.io/managed-by": "neo4j-operator",
		"neo4j.com/component":          "storage",
	}
}

func newVolumeSnapshot() *unstructured.Unstructured {
	vs := &unstructured.Unstructured{}
	vs.SetGroupVersionKind(volumeSnapshotGVK)
	return vs
}

// checkpointer runs a checkpoint on the Neo4j default database. A test
// replaces it.
var checkpointer = func(ctx context.Context, target boltTarget, user, password string) error {
	return runQuery(ctx, target, user, password, "neo4j", "CALL db.checkpoint()", nil)
}

// validateVolumeSnapshotClass rejects a VolumeSnapshotClass that does not
// exist, so the Instance reports it instead of Backups hanging.
func validateVolumeSnapshotClass(c *controller.Context) error {
	resolved, err := c.BackupVolumeSnapshot()
	if err != nil || resolved == nil || !resolved.Apply() || resolved.Entry.ClassName == "" {
		return err
	}
	class := &unstructured.Unstructured{}
	class.SetGroupVersionKind(volumeSnapshotClassGVK)
	err = c.Client().Get(c.Context(), client.ObjectKey{Name: resolved.Entry.ClassName}, class)
	switch {
	case err == nil:
		return nil
	case apierrors.IsNotFound(err), isNoMatch(err):
		c.RejectVolumeSnapshot(fmt.Errorf("VolumeSnapshotClass %q not found", resolved.Entry.ClassName))
		return nil
	default:
		return fmt.Errorf("get VolumeSnapshotClass %q: %w", resolved.Entry.ClassName, err)
	}
}

// isNoMatch tells whether the cluster has no VolumeSnapshot API.
func isNoMatch(err error) bool {
	return err != nil && apimeta.IsNoMatchError(err)
}

func syncVolumeSnapshotBackup(c *controller.Context, backup *backupv1alpha1.Backup) (controller.BackupExecutionStatus, error) {
	vs := newVolumeSnapshot()
	err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: backup.Namespace, Name: backup.Name}, vs)
	switch {
	case apierrors.IsNotFound(err):
		if backup.Status.OperatorBackupRef != nil {
			return controller.BackupExecutionStatus{
				State:             backupv1alpha1.BackupStateFailed,
				OperatorBackupRef: backup.Status.OperatorBackupRef,
				Message:           fmt.Sprintf("VolumeSnapshot %q no longer exists", backup.Name),
			}, nil
		}
		if blocked, err := volumeSnapshotBackupBlocker(c); err != nil || blocked != nil {
			if blocked != nil {
				return *blocked, nil
			}
			return controller.BackupExecutionStatus{}, err
		}
		checkpoint(c)
		vs, err = createVolumeSnapshot(c, backup)
		if err != nil {
			return controller.BackupExecutionStatus{}, err
		}
	case isNoMatch(err):
		return controller.BackupExecutionStatus{
			State:   backupv1alpha1.BackupStateFailed,
			Message: "the cluster has no VolumeSnapshot API: install the CSI external-snapshotter",
		}, nil
	case err != nil:
		return controller.BackupExecutionStatus{}, fmt.Errorf("get VolumeSnapshot: %w", err)
	}
	return volumeSnapshotStatus(vs), nil
}

// volumeSnapshotBackupBlocker returns the status to report instead of taking
// the snapshot, or nil when it can be taken.
func volumeSnapshotBackupBlocker(c *controller.Context) (*controller.BackupExecutionStatus, error) {
	in := c.Instance()
	if in.Spec.Backup == nil || !in.Spec.Backup.Enabled || in.Spec.Backup.VolumeSnapshot == nil {
		return &controller.BackupExecutionStatus{
			State:   backupv1alpha1.BackupStateFailed,
			Message: fmt.Sprintf("Instance %q does not enable volume snapshot backups in spec.backup.volumeSnapshot", in.Name),
		}, nil
	}
	if in.GetTopologyType() != common.TopologyStandalone {
		return &controller.BackupExecutionStatus{
			State:   backupv1alpha1.BackupStateFailed,
			Message: "volume snapshot backups need the standalone topology",
		}, nil
	}
	if err := validateVolumeSnapshotClass(c); err != nil {
		return nil, err
	}
	resolved, err := c.BackupVolumeSnapshot()
	if err != nil {
		return nil, err
	}
	if !resolved.Apply() {
		return &controller.BackupExecutionStatus{
			State: backupv1alpha1.BackupStatePending, Message: resolved.Message,
		}, nil
	}
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(pvc, dataPVCName(c.Name())); err != nil {
		if apierrors.IsNotFound(err) {
			return &controller.BackupExecutionStatus{
				State: backupv1alpha1.BackupStatePending, Message: "waiting for the Neo4j data volume",
			}, nil
		}
		return nil, fmt.Errorf("get data volume: %w", err)
	}
	if pvc.Status.Phase != corev1.ClaimBound {
		return &controller.BackupExecutionStatus{
			State: backupv1alpha1.BackupStatePending, Message: "waiting for the Neo4j data volume to be bound",
		}, nil
	}
	return nil, nil
}

// checkpoint flushes Neo4j's page cache to the store before the snapshot, so
// that recovery from it replays less of the transaction log. The snapshot is
// consistent without it: a failed checkpoint does not stop the backup.
func checkpoint(c *controller.Context) {
	logger := log.FromContext(c.Context())
	live := &neo4jv1.Neo4j{}
	if err := c.Get(live, c.Name()); err != nil || live.Status.Phase != neo4jv1.Neo4jPhaseRunning {
		return
	}
	details, err := connectionDetails(c, live)
	if err != nil {
		logger.Info("Skipping checkpoint before snapshot", "reason", err.Error())
		return
	}
	target, err := adminBoltTarget(c)
	if err != nil {
		logger.Info("Skipping checkpoint before snapshot", "reason", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(c.Context(), 30*time.Second)
	defer cancel()
	if err := checkpointer(ctx, target, details.Username, details.Password); err != nil {
		logger.Info("Checkpoint before snapshot failed; the snapshot is still crash-consistent", "error", err.Error())
	}
}

func createVolumeSnapshot(c *controller.Context, backup *backupv1alpha1.Backup) (*unstructured.Unstructured, error) {
	vs := newVolumeSnapshot()
	vs.SetName(backup.Name)
	vs.SetNamespace(backup.Namespace)
	vs.SetLabels(map[string]string{
		"app.kubernetes.io/instance":   c.Name(),
		"app.kubernetes.io/managed-by": "everest",
	})
	// An annotation, not a label: a Backup name can be longer than a label
	// value may be.
	vs.SetAnnotations(map[string]string{snapshotBackupAnnotation: backup.Name})
	spec := map[string]any{
		"source": map[string]any{"persistentVolumeClaimName": dataPVCName(c.Name())},
	}
	if resolved, _ := c.BackupVolumeSnapshot(); resolved != nil && resolved.Entry.ClassName != "" {
		spec["volumeSnapshotClassName"] = resolved.Entry.ClassName
	}
	vs.Object["spec"] = spec
	// No owner: the Backup's deletion policy decides what happens to the
	// snapshot (see CleanupBackup).
	if err := c.Client().Create(c.Context(), vs); err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("create VolumeSnapshot: %w", err)
	}
	return vs, nil
}

func volumeSnapshotStatus(vs *unstructured.Unstructured) controller.BackupExecutionStatus {
	out := controller.BackupExecutionStatus{
		State: backupv1alpha1.BackupStateRunning,
		OperatorBackupRef: &commonv1alpha1.TypedObjectRef{
			Group: volumeSnapshotGroup, Kind: volumeSnapshotKind, Name: vs.GetName(),
		},
	}
	created := vs.GetCreationTimestamp()
	if !created.IsZero() {
		out.StartedAt = &created
	}
	if msg, _, _ := unstructured.NestedString(vs.Object, "status", "error", "message"); msg != "" {
		// The snapshot controller retries; a lasting error shows here.
		out.Message = msg
	}
	ready, _, _ := unstructured.NestedBool(vs.Object, "status", "readyToUse")
	if !ready {
		return out
	}
	out.State = backupv1alpha1.BackupStateSucceeded
	out.Message = ""
	if at, _, _ := unstructured.NestedString(vs.Object, "status", "creationTime"); at != "" {
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			completed := metav1.NewTime(t)
			out.CompletedAt = &completed
		}
	}
	if size, _, _ := unstructured.NestedString(vs.Object, "status", "restoreSize"); size != "" {
		if q, err := resource.ParseQuantity(size); err == nil {
			text := strconv.FormatInt(q.Value(), 10)
			out.Size = &text
		}
	}
	return out
}

// cleanupVolumeSnapshotBackup deletes the snapshot under the Delete policy
// and leaves it under Retain.
func cleanupVolumeSnapshotBackup(c *controller.Context, backup *backupv1alpha1.Backup) (bool, error) {
	if backup.Spec.DeletionPolicy == backupv1alpha1.BackupDeletionPolicyRetain {
		return true, nil
	}
	vs := newVolumeSnapshot()
	err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: backup.Namespace, Name: backup.Name}, vs)
	if apierrors.IsNotFound(err) || isNoMatch(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("get VolumeSnapshot for cleanup: %w", err)
	}
	if vs.GetAnnotations()[snapshotBackupAnnotation] != backup.Name {
		// Not one this provider took for the Backup: leave it.
		return true, nil
	}
	if vs.GetDeletionTimestamp().IsZero() {
		if err := c.Client().Delete(c.Context(), vs); err != nil && !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("delete VolumeSnapshot: %w", err)
		}
	}
	return false, nil
}

// syncVolumeSnapshotRestore reports a seed from a volume snapshot, which
// Sync did before it created Neo4j: the data volume was created from the
// snapshot. A running Neo4j cannot take a new data volume, so a snapshot
// cannot be restored in place.
func syncVolumeSnapshotRestore(c *controller.Context, restore *backupv1alpha1.Restore, source *backupv1alpha1.Backup) (controller.RestoreExecutionStatus, error) {
	if !isDataSourceRestore(c, restore) {
		return controller.RestoreExecutionStatus{
			State: backupv1alpha1.RestoreStateFailed,
			Message: "a volume snapshot backup cannot be restored into a running Instance: " +
				"create a new Instance with spec.dataSource naming the Backup",
		}, nil
	}
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(pvc, dataPVCName(c.Name())); err != nil {
		if apierrors.IsNotFound(err) {
			return controller.RestoreExecutionStatus{
				State: backupv1alpha1.RestoreStatePending, Message: "waiting for the data volume to be created from the snapshot",
			}, nil
		}
		return controller.RestoreExecutionStatus{}, fmt.Errorf("get data volume: %w", err)
	}
	if pvc.Annotations[seedBackupAnnotation] != source.Name {
		return controller.RestoreExecutionStatus{
			State: backupv1alpha1.RestoreStateFailed,
			Message: fmt.Sprintf("data volume %q was not created from Backup %q; delete the Instance and its data volume, then create it again",
				pvc.Name, source.Name),
		}, nil
	}
	if pvc.Annotations[seedPreparedAnnotation] != "true" {
		return controller.RestoreExecutionStatus{
			State: backupv1alpha1.RestoreStateRunning, Message: "preparing the data volume created from the snapshot",
		}, nil
	}
	now := metav1.Now()
	return controller.RestoreExecutionStatus{
		State: backupv1alpha1.RestoreStateSucceeded,
		OperatorRestoreRef: &commonv1alpha1.TypedObjectRef{
			Kind: "PersistentVolumeClaim", Name: pvc.Name,
		},
		CompletedAt: &now,
	}, nil
}

// seedFromVolumeSnapshot prepares the data volume of a new Instance whose
// spec.dataSource names a volume snapshot Backup, before Neo4j is created:
// it creates the volume from the snapshot, then removes the source's system
// database from it, so that Neo4j creates a new one with this Instance's
// credentials and adopts the restored user database. It returns a wait error
// until Neo4j can be created, and nil once it can or when there is nothing to
// seed.
func seedFromVolumeSnapshot(c *controller.Context) error {
	ds := c.Instance().Spec.DataSource
	if ds == nil || ds.Type != backupv1alpha1.DataSourceTypeBackup || ds.Backup == nil {
		return nil
	}
	if exists, err := c.Exists(&neo4jv1.Neo4j{}, c.Name()); err != nil || exists {
		return err
	}
	source := &backupv1alpha1.Backup{}
	if err := c.Get(source, ds.Backup.BackupRef.Name); err != nil {
		if apierrors.IsNotFound(err) {
			// ReconcileDataSource reports a missing Backup once Neo4j runs;
			// a snapshot source cannot wait that long.
			return holdSeed(c, false, corev1alpha1.ReasonDataSourceWaitingForCluster,
				fmt.Sprintf("waiting for Backup %q", ds.Backup.BackupRef.Name))
		}
		return fmt.Errorf("get data source Backup: %w", err)
	}
	if source.Spec.VolumeSnapshot == nil {
		return nil
	}
	switch source.Status.State {
	case backupv1alpha1.BackupStateSucceeded:
	case backupv1alpha1.BackupStateFailed:
		return failSeed(c, fmt.Sprintf("Backup %q failed", source.Name))
	default:
		return holdSeed(c, false, corev1alpha1.ReasonDataSourceWaitingForCluster,
			fmt.Sprintf("waiting for Backup %q to succeed", source.Name))
	}

	pvc := &corev1.PersistentVolumeClaim{}
	err := c.Get(pvc, dataPVCName(c.Name()))
	switch {
	case apierrors.IsNotFound(err):
		return createSeedVolume(c, source)
	case err != nil:
		return fmt.Errorf("get data volume: %w", err)
	case pvc.Annotations[seedBackupAnnotation] != source.Name:
		return holdSeed(c, true, corev1alpha1.ReasonDataSourceWaitingForCluster,
			fmt.Sprintf("data volume %q already exists and was not created from Backup %q: delete it to seed the Instance",
				pvc.Name, source.Name))
	case pvc.Annotations[seedPreparedAnnotation] == "true":
		return nil
	}
	return prepareSeedVolume(c, pvc)
}

func holdSeed(c *controller.Context, blocked bool, reason, message string) error {
	c.SetDataSourceStatus(controller.DataSourceStatus{
		Done: false, State: controller.DataSourceStateWaiting, Blocked: blocked,
		Reason: reason, Message: message,
	})
	again := seedRecheck
	if blocked {
		again = seedHeldAgain
	}
	return controller.WaitForDuration(message, again)
}

// failSeed reports a seed that cannot succeed. Neo4j is not created: an
// empty database would look like a restored one.
func failSeed(c *controller.Context, message string) error {
	c.SetDataSourceStatus(controller.DataSourceStatus{
		Done: true, State: controller.DataSourceStateFailed,
		Reason: corev1alpha1.ReasonDataSourceFailed, Message: message,
	})
	return controller.WaitForDuration(message, seedHeldAgain)
}

func createSeedVolume(c *controller.Context, source *backupv1alpha1.Backup) error {
	vs := newVolumeSnapshot()
	err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: source.Namespace, Name: source.Name}, vs)
	if apierrors.IsNotFound(err) || isNoMatch(err) {
		return failSeed(c, fmt.Sprintf("VolumeSnapshot %q of Backup %q no longer exists", source.Name, source.Name))
	}
	if err != nil {
		return fmt.Errorf("get VolumeSnapshot: %w", err)
	}
	if ready, _, _ := unstructured.NestedBool(vs.Object, "status", "readyToUse"); !ready {
		return holdSeed(c, false, corev1alpha1.ReasonDataSourceWaitingForCluster,
			fmt.Sprintf("waiting for VolumeSnapshot %q to be ready", vs.GetName()))
	}

	size := resource.MustParse("10Gi")
	var class *string
	if storage := c.Instance().Spec.Components[common.ComponentEngine].Storage; storage != nil {
		if !storage.Size.IsZero() {
			size = storage.Size.DeepCopy()
		}
		class = storage.StorageClass
	}
	if restoreSize, _, _ := unstructured.NestedString(vs.Object, "status", "restoreSize"); restoreSize != "" {
		if q, err := resource.ParseQuantity(restoreSize); err == nil && q.Cmp(size) > 0 {
			size = q
		}
	}
	apiGroup := volumeSnapshotGroup
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      dataPVCName(c.Name()),
			Namespace: c.Namespace(),
			Labels:    dataPVCLabels(c.Name()),
			Annotations: map[string]string{
				seedBackupAnnotation: source.Name,
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: class,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: size},
			},
			DataSource: &corev1.TypedLocalObjectReference{
				APIGroup: &apiGroup, Kind: volumeSnapshotKind, Name: vs.GetName(),
			},
		},
	}
	// No owner: the StatefulSet adopts the claim and the Neo4j volume
	// retention policy applies to it as to any data volume.
	if err := c.Client().Create(c.Context(), pvc); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create data volume from VolumeSnapshot: %w", err)
	}
	return holdSeed(c, false, corev1alpha1.ReasonDataSourceRestoring,
		fmt.Sprintf("creating data volume %q from VolumeSnapshot %q", pvc.Name, vs.GetName()))
}

func seedJobName(instance string) string { return instance + "-seed" }

// prepareSeedVolume runs a Job that removes the source's system database and
// server identity from the new data volume, then marks the volume prepared.
func prepareSeedVolume(c *controller.Context, pvc *corev1.PersistentVolumeClaim) error {
	job := &batchv1.Job{}
	err := c.Get(job, seedJobName(c.Name()))
	if apierrors.IsNotFound(err) {
		job, err = buildSeedJob(c, pvc.Name)
		if err != nil {
			return err
		}
		if err := c.Apply(job); err != nil {
			return fmt.Errorf("create seed Job: %w", err)
		}
		return holdSeed(c, false, corev1alpha1.ReasonDataSourceRestoring, "preparing the restored data volume")
	}
	if err != nil {
		return fmt.Errorf("get seed Job: %w", err)
	}
	for _, cond := range job.Status.Conditions {
		if cond.Status != corev1.ConditionTrue {
			continue
		}
		switch cond.Type {
		case batchv1.JobComplete:
			patch := client.MergeFrom(pvc.DeepCopy())
			if pvc.Annotations == nil {
				pvc.Annotations = map[string]string{}
			}
			pvc.Annotations[seedPreparedAnnotation] = "true"
			if err := c.Client().Patch(c.Context(), pvc, patch); err != nil {
				return fmt.Errorf("mark data volume prepared: %w", err)
			}
			if err := c.Delete(job); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete seed Job: %w", err)
			}
			return nil
		case batchv1.JobFailed:
			return failSeed(c, fmt.Sprintf("preparing the restored data volume failed: %s", cond.Message))
		}
	}
	return holdSeed(c, false, corev1alpha1.ReasonDataSourceRestoring, "preparing the restored data volume")
}

// seedScript keeps the restored user databases and drops what identifies the
// source server: its system database (users, roles and the database
// registry, which Neo4j rebuilds on start) and its server id.
const seedScript = `set -eu
cd /data
rm -rf databases/system transactions/system server_id dbms/auth.ini
ls -la /data /data/databases
`

func buildSeedJob(c *controller.Context, claim string) (*batchv1.Job, error) {
	neo4j, err := buildNeo4j(c)
	if err != nil {
		return nil, err
	}
	backoff := int32(3)
	ttl := int32(3600)
	nonRoot := true
	noEscalation := false
	uid := neo4jUID
	policy := corev1.FSGroupChangeOnRootMismatch
	return &batchv1.Job{
		ObjectMeta: c.ObjectMeta(seedJobName(c.Name())),
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:        &nonRoot,
						RunAsUser:           &uid,
						RunAsGroup:          &uid,
						FSGroup:             &uid,
						FSGroupChangePolicy: &policy,
						SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:            "prepare",
						Image:           engineImage(neo4j),
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"sh", "-c", seedScript},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &noEscalation,
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
						VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
					}},
					Volumes: []corev1.Volume{{
						Name: "data",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim},
						},
					}},
				},
			},
		},
	}, nil
}

// engineImage is the image the operator runs Neo4j with.
func engineImage(neo4j *neo4jv1.Neo4j) string {
	repo := "docker.io/neo4j"
	if neo4j.Spec.Image != nil && neo4j.Spec.Image.Repository != "" {
		repo = neo4j.Spec.Image.Repository
	}
	if neo4j.Spec.Image != nil && neo4j.Spec.Image.Digest != "" {
		return repo + "@" + neo4j.Spec.Image.Digest
	}
	tag := neo4j.Spec.Version
	if neo4j.Spec.Edition == neo4jv1.EditionEnterprise {
		tag += "-enterprise"
	}
	return repo + ":" + tag
}
