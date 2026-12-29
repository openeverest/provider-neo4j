package provider

import (
	"context"
	"fmt"
	"sort"
	"time"

	backupv1alpha1 "github.com/openeverest/openeverest/v2/api/backup/v1alpha1"
	commonv1alpha1 "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/robfig/cron/v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/openeverest/provider-neo4j/internal/common"
)

const (
	// scheduledAtAnnotation records the fire time a scheduled Backup was
	// created for. The newest one tells the scheduler when the schedule
	// last ran, so it keeps no state of its own.
	scheduledAtAnnotation = "neo4j.providers.openeverest.io/scheduled-at"

	// newScheduleGrace is how late a schedule that has never run may still
	// take the run it was due for, e.g. across a provider restart. Older
	// fire times are skipped so that adding a schedule does not take a
	// backup at once.
	newScheduleGrace = 10 * time.Minute

	// overlapRecheck re-examines a schedule whose previous Backup is still
	// running; the Backup watch usually wakes the scheduler sooner.
	overlapRecheck = time.Minute

	// maxCronSteps bounds the walk from the last run to now.
	maxCronSteps = 1 << 20
)

// cronParser reads schedules as standard five-field cron expressions,
// evaluated in UTC unless they start with CRON_TZ=.
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// VolumeSnapshotScheduler runs spec.backup.volumeSnapshot.schedules. The
// runtime leaves schedules to the engine's operator, and the Neo4j operator
// has no volume snapshots, so the provider creates the scheduled Backups
// and applies their retention itself.
type VolumeSnapshotScheduler struct {
	Client client.Client
	// Now returns the current time; tests replace it.
	Now func() time.Time
}

// SetupWithManager registers the scheduler. It wakes for the provider's
// Instances and for changes to their scheduled Backups, and otherwise
// sleeps until the next fire time.
func (s *VolumeSnapshotScheduler) SetupWithManager(mgr ctrl.Manager) error {
	if s.Now == nil {
		s.Now = time.Now
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("neo4j-volume-snapshot-schedule").
		For(&corev1alpha1.Instance{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			in, ok := obj.(*corev1alpha1.Instance)
			return ok && in.Spec.ProviderRef.Name == common.ProviderName
		}))).
		Watches(&backupv1alpha1.Backup{}, handler.EnqueueRequestsFromMapFunc(scheduledBackupInstance)).
		Complete(s)
}

func scheduledBackupInstance(_ context.Context, obj client.Object) []reconcile.Request {
	backup, ok := obj.(*backupv1alpha1.Backup)
	if !ok || backup.Spec.ScheduleName == "" || backup.Spec.VolumeSnapshot == nil || backup.Spec.Origin.InstanceRef == nil {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{
		Namespace: backup.Namespace, Name: backup.Spec.Origin.InstanceRef.Name,
	}}}
}

// Reconcile creates the Backups that are due, deletes those past their
// schedule's retention, and asks to be called again at the next fire time.
func (s *VolumeSnapshotScheduler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	in := &corev1alpha1.Instance{}
	if err := s.Client.Get(ctx, req.NamespacedName, in); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	schedules := activeSnapshotSchedules(in)
	if len(schedules) == 0 {
		return reconcile.Result{}, nil
	}

	list := &backupv1alpha1.BackupList{}
	if err := s.Client.List(ctx, list, client.InNamespace(in.Namespace)); err != nil {
		return reconcile.Result{}, fmt.Errorf("list Backups: %w", err)
	}
	bySchedule := map[string][]*backupv1alpha1.Backup{}
	for i := range list.Items {
		backup := &list.Items[i]
		if backup.Spec.ScheduleName == "" || backup.Spec.VolumeSnapshot == nil ||
			backup.Spec.Origin.InstanceRef == nil || backup.Spec.Origin.InstanceRef.Name != in.Name ||
			!backup.DeletionTimestamp.IsZero() {
			continue
		}
		bySchedule[backup.Spec.ScheduleName] = append(bySchedule[backup.Spec.ScheduleName], backup)
	}

	now := s.Now().UTC()
	var requeue time.Duration
	wakeIn := func(d time.Duration) {
		if d > 0 && (requeue == 0 || d < requeue) {
			requeue = d
		}
	}
	for _, schedule := range schedules {
		sched, err := cronParser.Parse(schedule.Cron)
		if err != nil {
			// Validation rejects such a cron; one that slipped through
			// must not stop the other schedules.
			log.FromContext(ctx).Info("Skipping volume snapshot schedule with an invalid cron",
				"schedule", schedule.Name, "cron", schedule.Cron, "error", err.Error())
			continue
		}
		backups := bySchedule[schedule.Name]
		sortNewestFirst(backups)

		if due, ok := dueFireTime(sched, lastRun(in, backups, now), now); ok {
			if running := unfinished(backups); running != nil {
				log.FromContext(ctx).Info("Skipping a scheduled volume snapshot: the previous one has not finished",
					"schedule", schedule.Name, "backup", running.Name)
				wakeIn(overlapRecheck)
			} else {
				backup := scheduledBackup(in, schedule.Name, due)
				if err := s.Client.Create(ctx, backup); err != nil && !apierrors.IsAlreadyExists(err) {
					return reconcile.Result{}, fmt.Errorf("create scheduled Backup %q: %w", backup.Name, err)
				}
				backups = append([]*backupv1alpha1.Backup{backup}, backups...)
			}
		}

		expired, err := expiredBackups(schedule.Retention, backups, now)
		if err != nil {
			log.FromContext(ctx).Info("Skipping retention of volume snapshot schedule",
				"schedule", schedule.Name, "error", err.Error())
		}
		for _, backup := range expired {
			if err := s.Client.Delete(ctx, backup); client.IgnoreNotFound(err) != nil {
				return reconcile.Result{}, fmt.Errorf("delete expired Backup %q: %w", backup.Name, err)
			}
		}

		if next := sched.Next(now); !next.IsZero() {
			wakeIn(next.Sub(now) + time.Second)
		}
	}
	return reconcile.Result{RequeueAfter: requeue}, nil
}

// activeSnapshotSchedules returns the schedules that should run now: the
// enabled ones of a running standalone Instance with backups on.
func activeSnapshotSchedules(in *corev1alpha1.Instance) []corev1alpha1.InstanceVolumeSnapshotSchedule {
	if in.Spec.ProviderRef.Name != common.ProviderName || !in.DeletionTimestamp.IsZero() || in.StopRequested() ||
		in.GetTopologyType() != common.TopologyStandalone ||
		in.Spec.Backup == nil || !in.Spec.Backup.Enabled || in.Spec.Backup.VolumeSnapshot == nil {
		return nil
	}
	var active []corev1alpha1.InstanceVolumeSnapshotSchedule
	for _, schedule := range in.Spec.Backup.VolumeSnapshot.Schedules {
		if schedule.Enabled {
			active = append(active, schedule)
		}
	}
	return active
}

// lastRun is when the schedule last fired. A schedule that never ran
// counts from when the Instance was created, but no further back than
// newScheduleGrace.
func lastRun(in *corev1alpha1.Instance, newestFirst []*backupv1alpha1.Backup, now time.Time) time.Time {
	if len(newestFirst) > 0 {
		return scheduledAt(newestFirst[0])
	}
	since := now.Add(-newScheduleGrace)
	if created := in.CreationTimestamp.Time; created.After(since) {
		since = created
	}
	return since
}

// dueFireTime returns the latest fire time after since that is not after
// now. However many fire times were missed, only the latest is run.
func dueFireTime(sched cron.Schedule, since, now time.Time) (time.Time, bool) {
	var due time.Time
	t := sched.Next(since)
	for step := 0; !t.IsZero() && !t.After(now); step++ {
		if step == maxCronSteps {
			return now.Truncate(time.Minute), true
		}
		due = t
		t = sched.Next(t)
	}
	return due, !due.IsZero()
}

func scheduledBackup(in *corev1alpha1.Instance, schedule string, at time.Time) *backupv1alpha1.Backup {
	return &backupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			// One name per fire time: creating it again is a no-op.
			Name:      fmt.Sprintf("%s-%s-%s", in.Name, schedule, at.UTC().Format("200601021504")),
			Namespace: in.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/instance":   in.Name,
				"app.kubernetes.io/managed-by": "everest",
			},
			Annotations: map[string]string{scheduledAtAnnotation: at.UTC().Format(time.RFC3339)},
		},
		Spec: backupv1alpha1.BackupSpec{
			Origin: backupv1alpha1.BackupOrigin{
				Type:        backupv1alpha1.BackupOriginTypeInstance,
				InstanceRef: &commonv1alpha1.ObjectRef{Name: in.Name},
			},
			ClassRef:       in.Spec.Backup.ClassRef,
			VolumeSnapshot: &backupv1alpha1.BackupVolumeSnapshot{},
			ScheduleName:   schedule,
			// Retention deletes old Backups; their snapshots must go too.
			DeletionPolicy: backupv1alpha1.BackupDeletionPolicyDelete,
		},
	}
}

func scheduledAt(backup *backupv1alpha1.Backup) time.Time {
	if at, err := time.Parse(time.RFC3339, backup.Annotations[scheduledAtAnnotation]); err == nil {
		return at
	}
	return backup.CreationTimestamp.Time
}

func sortNewestFirst(backups []*backupv1alpha1.Backup) {
	sort.SliceStable(backups, func(i, j int) bool {
		return scheduledAt(backups[i]).After(scheduledAt(backups[j]))
	})
}

func finished(backup *backupv1alpha1.Backup) bool {
	switch backup.Status.State {
	case backupv1alpha1.BackupStateSucceeded, backupv1alpha1.BackupStateFailed, backupv1alpha1.BackupStateError:
		return true
	}
	return false
}

func unfinished(backups []*backupv1alpha1.Backup) *backupv1alpha1.Backup {
	for _, backup := range backups {
		if !finished(backup) {
			return backup
		}
	}
	return nil
}

// expiredBackups returns the finished Backups a schedule's retention no
// longer keeps. Only Succeeded Backups count towards it, and the newest
// Succeeded one is always kept, so failing runs never leave the schedule
// without a backup.
func expiredBackups(retention *corev1alpha1.BackupScheduleRetention, newestFirst []*backupv1alpha1.Backup, now time.Time) ([]*backupv1alpha1.Backup, error) {
	policy, err := backupRetention(retention)
	if err != nil || policy == nil {
		return nil, err
	}
	keep := func(succeeded int, backup *backupv1alpha1.Backup) bool {
		if policy.KeepLast != nil {
			return succeeded < int(*policy.KeepLast)
		}
		if policy.KeepDays != nil {
			return !scheduledAt(backup).Before(now.AddDate(0, 0, -int(*policy.KeepDays)))
		}
		return true
	}
	var expired []*backupv1alpha1.Backup
	succeeded := 0
	for _, backup := range newestFirst {
		if !finished(backup) {
			continue
		}
		ok := backup.Status.State == backupv1alpha1.BackupStateSucceeded
		if (ok && succeeded == 0) || keep(succeeded, backup) {
			if ok {
				succeeded++
			}
			continue
		}
		expired = append(expired, backup)
	}
	return expired, nil
}
