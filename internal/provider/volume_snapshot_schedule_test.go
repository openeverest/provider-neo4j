package provider

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	backupv1alpha1 "github.com/openeverest/openeverest/v2/api/backup/v1alpha1"
	commonv1alpha1 "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
)

var scheduleEpoch = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func scheduledInstance(t *testing.T, created time.Time, schedules ...corev1alpha1.InstanceVolumeSnapshotSchedule) *corev1alpha1.Instance {
	t.Helper()
	in := snapshotInstance(t, "")
	in.CreationTimestamp = metav1.NewTime(created)
	in.Spec.Backup.VolumeSnapshot.Schedules = schedules
	return in
}

func everyTenMinutes(retention *corev1alpha1.BackupScheduleRetention) corev1alpha1.InstanceVolumeSnapshotSchedule {
	return corev1alpha1.InstanceVolumeSnapshotSchedule{Name: "often", Enabled: true, Cron: "*/10 * * * *", Retention: retention}
}

func pastScheduledBackup(in *corev1alpha1.Instance, at time.Time, state backupv1alpha1.BackupState) *backupv1alpha1.Backup {
	backup := scheduledBackup(in, "often", at)
	backup.Status.State = state
	return backup
}

// runScheduler reconciles the Instance at now and returns the result and the
// names of the scheduled Backups that are left, oldest first.
func runScheduler(t *testing.T, in *corev1alpha1.Instance, now time.Time, backups ...client.Object) (reconcile.Result, []string) {
	t.Helper()
	_, cl := snapshotContext(t, in, backups...)
	s := &VolumeSnapshotScheduler{Client: cl, Now: func() time.Time { return now }}
	res, err := s.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "db", Name: "graph"}})
	require.NoError(t, err)

	list := &backupv1alpha1.BackupList{}
	require.NoError(t, cl.List(context.Background(), list, client.InNamespace("db")))
	var names []string
	for _, backup := range list.Items {
		names = append(names, backup.Name)
	}
	sort.Strings(names)
	return res, names
}

func TestVolumeSnapshotSchedulerTakesDueBackup(t *testing.T) {
	t.Parallel()
	in := scheduledInstance(t, scheduleEpoch, everyTenMinutes(nil))

	res, names := runScheduler(t, in, scheduleEpoch.Add(5*time.Minute))
	assert.Empty(t, names, "nothing is due before the first fire time")
	assert.Equal(t, 5*time.Minute+time.Second, res.RequeueAfter, "wakes up at the next fire time")

	_, cl := snapshotContext(t, in)
	s := &VolumeSnapshotScheduler{Client: cl, Now: func() time.Time { return scheduleEpoch.Add(12 * time.Minute) }}
	res, err := s.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "db", Name: "graph"}})
	require.NoError(t, err)
	assert.Equal(t, 8*time.Minute+time.Second, res.RequeueAfter)

	backup := &backupv1alpha1.Backup{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "db", Name: "graph-often-202612010010"}, backup))
	assert.Equal(t, "often", backup.Spec.ScheduleName)
	assert.Equal(t, &backupv1alpha1.BackupVolumeSnapshot{}, backup.Spec.VolumeSnapshot)
	assert.Equal(t, backupv1alpha1.BackupOrigin{
		Type: backupv1alpha1.BackupOriginTypeInstance, InstanceRef: &commonv1alpha1.ObjectRef{Name: "graph"},
	}, backup.Spec.Origin)
	assert.Equal(t, "neo4j-backup", backup.Spec.ClassRef.Name)
	assert.Equal(t, backupv1alpha1.BackupDeletionPolicyDelete, backup.Spec.DeletionPolicy,
		"retention must remove the snapshot with the Backup")
	assert.Equal(t, "2026-12-01T00:10:00Z", backup.Annotations[scheduledAtAnnotation])

	// A second pass at the same time finds the run already taken.
	_, err = s.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "db", Name: "graph"}})
	require.NoError(t, err)
	list := &backupv1alpha1.BackupList{}
	require.NoError(t, cl.List(context.Background(), list))
	assert.Len(t, list.Items, 1)
}

func TestVolumeSnapshotSchedulerCatchesUpOnce(t *testing.T) {
	t.Parallel()
	in := scheduledInstance(t, scheduleEpoch, everyTenMinutes(nil))
	last := pastScheduledBackup(in, scheduleEpoch.Add(10*time.Minute), backupv1alpha1.BackupStateSucceeded)

	_, names := runScheduler(t, in, scheduleEpoch.Add(3*time.Hour+time.Minute), last)
	assert.Equal(t, []string{"graph-often-202612010010", "graph-often-202612010300"}, names,
		"only the latest missed run is taken")
}

func TestVolumeSnapshotSchedulerNewScheduleOnOldInstance(t *testing.T) {
	t.Parallel()
	in := scheduledInstance(t, scheduleEpoch.AddDate(0, -1, 0),
		corev1alpha1.InstanceVolumeSnapshotSchedule{Name: "often", Enabled: true, Cron: "0 3 * * *"})

	_, names := runScheduler(t, in, scheduleEpoch.Add(12*time.Hour))
	assert.Empty(t, names, "adding a schedule does not take a backup for a fire time long past")

	_, names = runScheduler(t, in, scheduleEpoch.Add(3*time.Hour+2*time.Minute))
	assert.Equal(t, []string{"graph-often-202612010300"}, names, "a run missed by moments is still taken")
}

func TestVolumeSnapshotSchedulerSkipsOverlap(t *testing.T) {
	t.Parallel()
	in := scheduledInstance(t, scheduleEpoch, everyTenMinutes(nil))
	for _, state := range []backupv1alpha1.BackupState{"", backupv1alpha1.BackupStatePending, backupv1alpha1.BackupStateRunning} {
		running := pastScheduledBackup(in, scheduleEpoch.Add(10*time.Minute), state)
		res, names := runScheduler(t, in, scheduleEpoch.Add(21*time.Minute), running)
		assert.Equal(t, []string{"graph-often-202612010010"}, names, "state %q", state)
		assert.Equal(t, overlapRecheck, res.RequeueAfter, "state %q", state)
	}
}

func TestVolumeSnapshotSchedulerSkipsInactiveSchedules(t *testing.T) {
	t.Parallel()
	tests := map[string]func(*corev1alpha1.Instance){
		"schedule disabled": func(in *corev1alpha1.Instance) { in.Spec.Backup.VolumeSnapshot.Schedules[0].Enabled = false },
		"backups disabled":  func(in *corev1alpha1.Instance) { in.Spec.Backup.Enabled = false },
		"instance stopped": func(in *corev1alpha1.Instance) {
			in.Spec.Lifecycle = &corev1alpha1.InstanceLifecycleSpec{RunPolicy: corev1alpha1.InstanceLifecycleRunPolicyStopped}
		},
		"another provider": func(in *corev1alpha1.Instance) { in.Spec.ProviderRef.Name = "postgresql" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := scheduledInstance(t, scheduleEpoch, everyTenMinutes(nil))
			mutate(in)
			res, names := runScheduler(t, in, scheduleEpoch.Add(12*time.Minute))
			assert.Empty(t, names)
			assert.Zero(t, res.RequeueAfter)
		})
	}
}

func TestVolumeSnapshotSchedulerRetention(t *testing.T) {
	t.Parallel()
	in := scheduledInstance(t, scheduleEpoch, everyTenMinutes(nil))
	at := func(minutes int) time.Time { return scheduleEpoch.Add(time.Duration(minutes) * time.Minute) }
	history := func() []client.Object {
		return []client.Object{
			pastScheduledBackup(in, at(10), backupv1alpha1.BackupStateSucceeded),
			pastScheduledBackup(in, at(20), backupv1alpha1.BackupStateFailed),
			pastScheduledBackup(in, at(30), backupv1alpha1.BackupStateSucceeded),
			pastScheduledBackup(in, at(40), backupv1alpha1.BackupStateFailed),
			pastScheduledBackup(in, at(50), backupv1alpha1.BackupStateSucceeded),
			pastScheduledBackup(in, at(60), backupv1alpha1.BackupStateFailed),
			// Not finished: never deleted, and holds the next run back.
			pastScheduledBackup(in, at(70), backupv1alpha1.BackupStateRunning),
		}
	}

	t.Run("count", func(t *testing.T) {
		t.Parallel()
		in := in.DeepCopy()
		in.Spec.Backup.VolumeSnapshot.Schedules = []corev1alpha1.InstanceVolumeSnapshotSchedule{everyTenMinutes(
			&corev1alpha1.BackupScheduleRetention{Type: corev1alpha1.BackupScheduleRetentionTypeCount, Count: ptr.To[int32](2)})}
		_, names := runScheduler(t, in, at(75), history()...)
		assert.Equal(t, []string{
			"graph-often-202612010030", "graph-often-202612010040", "graph-often-202612010050",
			"graph-often-202612010100", "graph-often-202612010110",
		}, names, "keeps the two newest successes and the failures since the older of them")
	})

	t.Run("time keeps the newest success", func(t *testing.T) {
		t.Parallel()
		in := in.DeepCopy()
		in.Spec.Backup.VolumeSnapshot.Schedules = []corev1alpha1.InstanceVolumeSnapshotSchedule{everyTenMinutes(
			&corev1alpha1.BackupScheduleRetention{Type: corev1alpha1.BackupScheduleRetentionTypeTime, Duration: "1d"})}
		_, names := runScheduler(t, in, at(75).AddDate(0, 0, 2), history()...)
		assert.Equal(t, []string{"graph-often-202612010050", "graph-often-202612010110"}, names,
			"everything past the window goes except the newest success and the unfinished run")
	})
}
