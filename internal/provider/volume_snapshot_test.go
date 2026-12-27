package provider

import (
	"context"
	"testing"

	neo4jv1 "github.com/neo4j/neo4j-kubernetes-operator/src/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	backupv1alpha1 "github.com/openeverest/openeverest/api/v2/backup/v1alpha1"
	commonv1alpha1 "github.com/openeverest/openeverest/api/v2/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/api/v2/core/v1alpha1"
	monitoringv1alpha1 "github.com/openeverest/openeverest/api/v2/monitoring/v1alpha1"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"

	"github.com/openeverest/provider-neo4j/definition"
	"github.com/openeverest/provider-neo4j/internal/common"
)

func snapshotInstance(t *testing.T, className string) *corev1alpha1.Instance {
	t.Helper()
	engine := validEngine()
	engine.Replicas = nil
	return &corev1alpha1.Instance{
		ObjectMeta: metav1.ObjectMeta{Name: "graph", Namespace: "db", UID: "graph-uid"},
		Spec: corev1alpha1.InstanceSpec{
			ProviderRef: commonv1alpha1.ObjectRef{Name: common.ProviderName},
			Topology:    &corev1alpha1.TopologySpec{Type: common.TopologyStandalone},
			Parameters: rawExtension(t, definition.Parameters{
				TLS: &definition.TLSParameters{Mode: definition.TLSModeDisabled},
			}),
			Components: map[string]corev1alpha1.ComponentSpec{common.ComponentEngine: engine},
			Backup: &corev1alpha1.InstanceBackupSpec{
				Enabled:        true,
				ClassRef:       commonv1alpha1.ObjectRef{Name: "neo4j-backup"},
				VolumeSnapshot: &corev1alpha1.InstanceBackupVolumeSnapshot{ClassName: className},
			},
		},
	}
}

func snapshotBackupClass() *backupv1alpha1.BackupClass {
	return &backupv1alpha1.BackupClass{
		ObjectMeta: metav1.ObjectMeta{Name: "neo4j-backup"},
		Spec: backupv1alpha1.BackupClassSpec{
			ExecutionMode: backupv1alpha1.BackupExecutionModeProviderManaged,
			VolumeSnapshot: &backupv1alpha1.BackupClassVolumeSnapshot{
				ClassName: backupv1alpha1.VolumeSnapshotOptionSupported,
			},
		},
	}
}

func snapshotClass(name string) *unstructured.Unstructured {
	class := &unstructured.Unstructured{}
	class.SetGroupVersionKind(volumeSnapshotClassGVK)
	class.SetName(name)
	class.Object["driver"] = "hostpath.csi.k8s.io"
	class.Object["deletionPolicy"] = "Delete"
	return class
}

func snapshotBackup(name string, policy backupv1alpha1.BackupDeletionPolicy) *backupv1alpha1.Backup {
	return &backupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "db"},
		Spec: backupv1alpha1.BackupSpec{
			Origin: backupv1alpha1.BackupOrigin{
				Type: backupv1alpha1.BackupOriginTypeInstance, InstanceRef: &commonv1alpha1.ObjectRef{Name: "graph"},
			},
			ClassRef:       commonv1alpha1.ObjectRef{Name: "neo4j-backup"},
			VolumeSnapshot: &backupv1alpha1.BackupVolumeSnapshot{},
			DeletionPolicy: policy,
		},
	}
}

func boundDataPVC() *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "data-graph-server-0", Namespace: "db"},
		Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
}

func snapshotContext(t *testing.T, instance *corev1alpha1.Instance, objects ...client.Object) (*controller.Context, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, batchv1.AddToScheme(scheme))
	require.NoError(t, corev1alpha1.AddToScheme(scheme))
	require.NoError(t, backupv1alpha1.AddToScheme(scheme))
	require.NoError(t, neo4jv1.AddToScheme(scheme))
	require.NoError(t, monitoringv1alpha1.AddToScheme(scheme))
	for _, gvk := range []struct{ kind, list string }{
		{volumeSnapshotKind, volumeSnapshotKind + "List"},
		{volumeSnapshotClassGVK.Kind, volumeSnapshotClassGVK.Kind + "List"},
	} {
		gv := volumeSnapshotGVK.GroupVersion()
		scheme.AddKnownTypeWithName(gv.WithKind(gvk.kind), &unstructured.Unstructured{})
		scheme.AddKnownTypeWithName(gv.WithKind(gvk.list), &unstructured.UnstructuredList{})
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(providerSpecFixture(t), instance, snapshotBackupClass()).
		WithObjects(objects...).
		Build()
	return controller.NewContext(context.Background(), cl, instance, common.ProviderName), cl
}

func getVolumeSnapshot(t *testing.T, cl client.Client, name string) *unstructured.Unstructured {
	t.Helper()
	vs := newVolumeSnapshot()
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "db", Name: name}, vs))
	return vs
}

// The backup is a snapshot of the standalone server's data volume, taken
// with the Instance's VolumeSnapshotClass, and succeeds when the snapshot is
// ready to use.
func TestSyncBackupTakesVolumeSnapshot(t *testing.T) {
	t.Parallel()
	backup := snapshotBackup("snap", backupv1alpha1.BackupDeletionPolicyDelete)
	c, cl := snapshotContext(t, snapshotInstance(t, "csi-snapclass"), backup, boundDataPVC(), snapshotClass("csi-snapclass"))

	status, err := (&Provider{}).SyncBackup(c, backup)
	require.NoError(t, err)
	assert.Equal(t, backupv1alpha1.BackupStateRunning, status.State)
	require.NotNil(t, status.OperatorBackupRef)
	assert.Equal(t, commonv1alpha1.TypedObjectRef{Group: volumeSnapshotGroup, Kind: volumeSnapshotKind, Name: "snap"},
		*status.OperatorBackupRef)

	vs := getVolumeSnapshot(t, cl, "snap")
	source, _, _ := unstructured.NestedString(vs.Object, "spec", "source", "persistentVolumeClaimName")
	assert.Equal(t, "data-graph-server-0", source)
	class, _, _ := unstructured.NestedString(vs.Object, "spec", "volumeSnapshotClassName")
	assert.Equal(t, "csi-snapclass", class)
	assert.Empty(t, vs.GetOwnerReferences(), "the deletion policy, not garbage collection, decides the snapshot's fate")
	assert.Equal(t, "snap", vs.GetAnnotations()[snapshotBackupAnnotation])
	for key, value := range vs.GetLabels() {
		assert.NotEqual(t, "snap", value, "label %s: a Backup name can exceed the 63-character label limit", key)
	}

	require.NoError(t, unstructured.SetNestedField(vs.Object, true, "status", "readyToUse"))
	require.NoError(t, unstructured.SetNestedField(vs.Object, "2Gi", "status", "restoreSize"))
	require.NoError(t, unstructured.SetNestedField(vs.Object, "2026-12-21T10:00:00Z", "status", "creationTime"))
	require.NoError(t, cl.Update(context.Background(), vs))
	backup.Status.OperatorBackupRef = status.OperatorBackupRef

	status, err = (&Provider{}).SyncBackup(c, backup)
	require.NoError(t, err)
	assert.Equal(t, backupv1alpha1.BackupStateSucceeded, status.State)
	require.NotNil(t, status.Size)
	assert.Equal(t, int64(2147483648), status.Size.Value())
	require.NotNil(t, status.CompletedAt)
	assert.Equal(t, "2026-12-21T10:00:00Z", status.CompletedAt.UTC().Format("2006-01-02T15:04:05Z"))
}

func TestSyncBackupVolumeSnapshotBlocked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mutate  func(*corev1alpha1.Instance)
		objects []client.Object
		want    backupv1alpha1.BackupState
	}{
		{
			name:    "the Instance does not enable volume snapshots",
			mutate:  func(in *corev1alpha1.Instance) { in.Spec.Backup.VolumeSnapshot = nil },
			objects: []client.Object{boundDataPVC()},
			want:    backupv1alpha1.BackupStateFailed,
		},
		{
			name:    "the VolumeSnapshotClass does not exist",
			mutate:  func(in *corev1alpha1.Instance) { in.Spec.Backup.VolumeSnapshot.ClassName = "missing" },
			objects: []client.Object{boundDataPVC()},
			want:    backupv1alpha1.BackupStatePending,
		},
		{
			name:   "the data volume does not exist yet",
			mutate: func(*corev1alpha1.Instance) {},
			want:   backupv1alpha1.BackupStatePending,
		},
		{
			name:    "the data volume is not bound yet",
			mutate:  func(*corev1alpha1.Instance) {},
			objects: []client.Object{unboundDataPVC()},
			want:    backupv1alpha1.BackupStatePending,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			instance := snapshotInstance(t, "")
			tt.mutate(instance)
			backup := snapshotBackup("snap", backupv1alpha1.BackupDeletionPolicyDelete)
			c, cl := snapshotContext(t, instance, append(tt.objects, backup)...)

			status, err := (&Provider{}).SyncBackup(c, backup)
			require.NoError(t, err)
			assert.Equal(t, tt.want, status.State, status.Message)
			assert.NotEmpty(t, status.Message)
			err = cl.Get(context.Background(), client.ObjectKey{Namespace: "db", Name: "snap"}, newVolumeSnapshot())
			assert.True(t, apierrors.IsNotFound(err), "no snapshot is taken: %v", err)
		})
	}
}

func unboundDataPVC() *corev1.PersistentVolumeClaim {
	pvc := boundDataPVC()
	pvc.Status.Phase = corev1.ClaimPending
	return pvc
}

func TestCleanupBackupFollowsDeletionPolicy(t *testing.T) {
	t.Parallel()
	for _, policy := range []backupv1alpha1.BackupDeletionPolicy{
		backupv1alpha1.BackupDeletionPolicyDelete, backupv1alpha1.BackupDeletionPolicyRetain,
	} {
		t.Run(string(policy), func(t *testing.T) {
			t.Parallel()
			backup := snapshotBackup("snap", policy)
			vs := newVolumeSnapshot()
			vs.SetName("snap")
			vs.SetNamespace("db")
			vs.SetAnnotations(map[string]string{snapshotBackupAnnotation: "snap"})
			c, cl := snapshotContext(t, snapshotInstance(t, ""), backup, vs)

			done, err := (&Provider{}).CleanupBackup(c, backup)
			require.NoError(t, err)
			err = cl.Get(context.Background(), client.ObjectKey{Namespace: "db", Name: "snap"}, newVolumeSnapshot())
			if policy == backupv1alpha1.BackupDeletionPolicyRetain {
				assert.True(t, done)
				assert.NoError(t, err, "Retain keeps the snapshot")
				return
			}
			assert.False(t, done, "cleanup waits for the snapshot to go")
			assert.True(t, apierrors.IsNotFound(err), "Delete removes the snapshot: %v", err)

			done, err = (&Provider{}).CleanupBackup(c, backup)
			require.NoError(t, err)
			assert.True(t, done)
		})
	}
}

func TestCleanupBackupLeavesForeignSnapshot(t *testing.T) {
	t.Parallel()
	backup := snapshotBackup("snap", backupv1alpha1.BackupDeletionPolicyDelete)
	vs := newVolumeSnapshot()
	vs.SetName("snap")
	vs.SetNamespace("db")
	c, cl := snapshotContext(t, snapshotInstance(t, ""), backup, vs)

	done, err := (&Provider{}).CleanupBackup(c, backup)
	require.NoError(t, err)
	assert.True(t, done)
	assert.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "db", Name: "snap"}, newVolumeSnapshot()),
		"a snapshot not taken for the Backup is not deleted with it")
}

func readySnapshot(name, restoreSize string) *unstructured.Unstructured {
	vs := newVolumeSnapshot()
	vs.SetName(name)
	vs.SetNamespace("db")
	vs.Object["status"] = map[string]any{"readyToUse": true, "restoreSize": restoreSize}
	return vs
}

func seededInstance(t *testing.T) *corev1alpha1.Instance {
	t.Helper()
	in := snapshotInstance(t, "")
	in.Name = "copy"
	in.UID = "copy-uid"
	in.Spec.DataSource = &backupv1alpha1.DataSource{
		Type:   backupv1alpha1.DataSourceTypeBackup,
		Backup: &backupv1alpha1.DataSourceBackup{BackupRef: commonv1alpha1.ObjectRef{Name: "snap"}},
	}
	return in
}

func succeededSnapshotBackup() *backupv1alpha1.Backup {
	backup := snapshotBackup("snap", backupv1alpha1.BackupDeletionPolicyDelete)
	backup.Status.State = backupv1alpha1.BackupStateSucceeded
	return backup
}

// Before Neo4j exists, the data volume of an Instance seeded from a snapshot
// is created from it and its system database removed; Neo4j is created only
// then.
func TestSeedFromVolumeSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c, cl := snapshotContext(t, seededInstance(t), succeededSnapshotBackup(), readySnapshot("snap", "20Gi"))

	err := seedFromVolumeSnapshot(c)
	require.True(t, controller.IsWaitError(err), "creating the volume holds Neo4j: %v", err)
	pvc := &corev1.PersistentVolumeClaim{}
	require.NoError(t, cl.Get(ctx, client.ObjectKey{Namespace: "db", Name: "data-copy-server-0"}, pvc))
	require.NotNil(t, pvc.Spec.DataSource)
	assert.Equal(t, volumeSnapshotKind, pvc.Spec.DataSource.Kind)
	assert.Equal(t, "snap", pvc.Spec.DataSource.Name)
	size := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	assert.Equal(t, 0, size.Cmp(resource.MustParse("20Gi")), "the volume holds the whole snapshot: %s", size.String())
	assert.Equal(t, "storage", pvc.Labels["neo4j.com/component"], "the operator manages the volume as its own")
	assert.Equal(t, "snap", pvc.Annotations[seedBackupAnnotation])
	ds := c.GetDataSourceStatus()
	require.NotNil(t, ds)
	assert.Equal(t, controller.DataSourceStateWaiting, ds.State)

	err = seedFromVolumeSnapshot(c)
	require.True(t, controller.IsWaitError(err), "preparing the volume holds Neo4j: %v", err)
	job := &batchv1.Job{}
	require.NoError(t, cl.Get(ctx, client.ObjectKey{Namespace: "db", Name: "copy-seed"}, job))
	pod := job.Spec.Template.Spec
	require.Len(t, pod.Containers, 1)
	assert.Contains(t, pod.Containers[0].Command[2], "databases/system")
	assert.Equal(t, "data-copy-server-0", pod.Volumes[0].PersistentVolumeClaim.ClaimName)

	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	require.NoError(t, cl.Status().Update(ctx, job))
	require.NoError(t, seedFromVolumeSnapshot(c), "a prepared volume lets Neo4j be created")
	require.NoError(t, cl.Get(ctx, client.ObjectKey{Namespace: "db", Name: "data-copy-server-0"}, pvc))
	assert.Equal(t, "true", pvc.Annotations[seedPreparedAnnotation])
	err = cl.Get(ctx, client.ObjectKey{Namespace: "db", Name: "copy-seed"}, &batchv1.Job{})
	assert.True(t, apierrors.IsNotFound(err), "the finished Job is removed: %v", err)
	require.NoError(t, seedFromVolumeSnapshot(c))
}

func TestSeedFromVolumeSnapshotHolds(t *testing.T) {
	t.Parallel()
	failed := succeededSnapshotBackup()
	failed.Status.State = backupv1alpha1.BackupStateFailed
	foreign := boundDataPVC()
	foreign.Name = "data-copy-server-0"
	tests := []struct {
		name    string
		objects []client.Object
		want    controller.DataSourceState
	}{
		{name: "the source Backup failed", objects: []client.Object{failed}, want: controller.DataSourceStateFailed},
		{name: "the snapshot is gone", objects: []client.Object{succeededSnapshotBackup()}, want: controller.DataSourceStateFailed},
		{
			name:    "the data volume already exists",
			objects: []client.Object{succeededSnapshotBackup(), readySnapshot("snap", "1Gi"), foreign},
			want:    controller.DataSourceStateWaiting,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, cl := snapshotContext(t, seededInstance(t), tt.objects...)

			err := seedFromVolumeSnapshot(c)
			require.True(t, controller.IsWaitError(err), "Neo4j is not created: %v", err)
			ds := c.GetDataSourceStatus()
			require.NotNil(t, ds)
			assert.Equal(t, tt.want, ds.State, ds.Message)
			err = cl.Get(context.Background(), client.ObjectKey{Namespace: "db", Name: "copy-seed"}, &batchv1.Job{})
			assert.True(t, apierrors.IsNotFound(err), "nothing touches the data volume: %v", err)
		})
	}
}

func TestSyncRestoreFromVolumeSnapshot(t *testing.T) {
	t.Parallel()
	in := seededInstance(t)
	prepared := boundDataPVC()
	prepared.Name = "data-copy-server-0"
	prepared.Annotations = map[string]string{seedBackupAnnotation: "snap", seedPreparedAnnotation: "true"}
	seed := &backupv1alpha1.Restore{
		ObjectMeta: metav1.ObjectMeta{Name: "copy" + controller.DataSourceRestoreNameSuffix, Namespace: "db"},
		Spec: backupv1alpha1.RestoreSpec{
			InstanceRef: commonv1alpha1.ObjectRef{Name: "copy"},
			DataSource:  *in.Spec.DataSource,
		},
	}
	seed.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(in, corev1alpha1.GroupVersion.WithKind("Instance"))}
	inPlace := seed.DeepCopy()
	inPlace.Name = "rollback"
	inPlace.OwnerReferences = nil
	preparing := prepared.DeepCopy()
	delete(preparing.Annotations, seedPreparedAnnotation)
	c, _ := snapshotContext(t, in, succeededSnapshotBackup(), preparing, seed)

	status, err := (&Provider{}).SyncRestore(c, seed)
	require.NoError(t, err)
	assert.Equal(t, backupv1alpha1.RestoreStateRunning, status.State, "a volume still being prepared is not a failure: %s", status.Message)

	c, _ = snapshotContext(t, in, succeededSnapshotBackup(), prepared, seed, inPlace)
	status, err = (&Provider{}).SyncRestore(c, seed)
	require.NoError(t, err)
	assert.Equal(t, backupv1alpha1.RestoreStateSucceeded, status.State, status.Message)

	status, err = (&Provider{}).SyncRestore(c, inPlace)
	require.NoError(t, err)
	assert.Equal(t, backupv1alpha1.RestoreStateFailed, status.State)
	assert.Contains(t, status.Message, "spec.dataSource")
}
