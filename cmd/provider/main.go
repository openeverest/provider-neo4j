// package main implements the provider-neo4j provider.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	neo4jv1 "github.com/neo4j/neo4j-kubernetes-operator/src/api/v1"
	"github.com/openeverest/openeverest/v2/provider-runtime/preflight"
	"github.com/openeverest/openeverest/v2/provider-runtime/reconciler"

	"github.com/openeverest/provider-neo4j/internal/operatorcrds"
	"github.com/openeverest/provider-neo4j/internal/provider"
)

// main is the entry point for the provider.
func main() {
	var serverPort int
	var metricsBindAddress string
	var preflightSpec string
	var applyOperatorCRDs bool
	var targetOperatorVersion string
	var allowTLSMountMigrationRestart bool
	var admission bool

	flag.IntVar(&serverPort, "server-port", 8082, "The port for the provider HTTP server.")
	flag.StringVar(&metricsBindAddress, "metrics-bind-address", ":8081", "The address the metrics endpoint binds to. Use 0 to disable.")
	flag.StringVar(&preflightSpec, "preflight-spec", "", "Run the upgrade preflight against the target Provider spec at this path and exit. Used by the chart's pre-upgrade hook.")
	flag.BoolVar(&applyOperatorCRDs, "apply-operator-crds", false, "With --preflight-spec, apply the bundled operator's CRDs once the preflight passes. Used by the chart's pre-upgrade hook.")
	flag.StringVar(&targetOperatorVersion, "target-operator-version", "", "The operator version the chart will install. Used by upgrade safety checks.")
	flag.BoolVar(&allowTLSMountMigrationRestart, "allow-operator-tls-migration-restart", false, "Allow the known one-time TLS Pod restart when upgrading to Neo4j operator 1.2.0.")
	flag.BoolVar(&admission, "admission", true, "Serve the Instance admission webhook, with the serving certificate the chart mounts.")
	flag.Parse()

	l := ctrl.Log.WithName("setup")
	ctx := ctrl.SetupSignalHandler()

	p := provider.New()

	if preflightSpec != "" {
		if !allowTLSMountMigrationRestart {
			if err := checkOperatorTLSMigrationRestart(ctx, os.Getenv("POD_NAMESPACE"), targetOperatorVersion); err != nil {
				fmt.Fprintln(os.Stderr, "upgrade preflight blocked:", err)
				os.Exit(1)
			}
		}
		if err := preflight.Run(ctx, p, preflight.Options{TargetSpecFile: preflightSpec}); err != nil {
			if !errors.Is(err, preflight.ErrUpgradeBlocked) {
				fmt.Fprintln(os.Stderr, "upgrade preflight could not run:", err)
			}
			os.Exit(1)
		}
		if applyOperatorCRDs {
			if err := applyBundledOperatorCRDs(ctx); err != nil {
				fmt.Fprintln(os.Stderr, "upgrade preflight could not apply the operator CRDs:", err)
				os.Exit(1)
			}
		}
		return
	}

	opts := []reconciler.ReconcilerOption{
		// Serve the health and readiness probes.
		reconciler.WithServer(reconciler.ServerConfig{Port: serverPort}),
	}

	if metricsBindAddress != "0" {
		opts = append(opts, reconciler.WithMetrics(metricsBindAddress))
	}

	if admission {
		opts = append(opts, reconciler.WithAdmission())
	}

	r, err := reconciler.New(ctx, p, opts...)
	if err != nil {
		l.Error(err, "unable to create reconciler")
		os.Exit(1)
	}

	// Backup imports list BackupStorages outside an Instance's reconcile.
	p.SetClient(r.GetManager().GetClient())

	// The Neo4j operator has no volume snapshots, so the provider runs their
	// schedules itself.
	if err := (&provider.VolumeSnapshotScheduler{Client: r.GetManager().GetClient()}).SetupWithManager(r.GetManager()); err != nil {
		l.Error(err, "unable to set up the volume snapshot scheduler")
		os.Exit(1)
	}

	if err := r.Start(ctx); err != nil {
		l.Error(err, "unable to start reconciler")
		os.Exit(1)
	}
}

func applyBundledOperatorCRDs(ctx context.Context) error {
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("get kubeconfig: %w", err)
	}
	c, err := client.New(cfg, client.Options{})
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}
	if err := operatorcrds.Apply(ctx, c); err != nil {
		return err
	}
	fmt.Println("operator CRDs applied")
	return nil
}

func checkOperatorTLSMigrationRestart(ctx context.Context, namespace, targetVersion string) error {
	if targetVersion != "1.2.0" {
		return nil
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("get kubeconfig: %w", err)
	}
	scheme := runtime.NewScheme()
	if err := appsv1.AddToScheme(scheme); err != nil {
		return fmt.Errorf("register apps scheme: %w", err)
	}
	if err := neo4jv1.AddToScheme(scheme); err != nil {
		return fmt.Errorf("register Neo4j scheme: %w", err)
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}
	return checkOperatorTLSMigrationRestartWithClient(ctx, c, namespace)
}

func checkOperatorTLSMigrationRestartWithClient(ctx context.Context, c client.Client, namespace string) error {
	deployment := &appsv1.Deployment{}
	key := client.ObjectKey{Namespace: namespace, Name: "neo4j-operator-controller-manager"}
	if err := c.Get(ctx, key, deployment); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("get installed Neo4j operator Deployment: %w", err)
	}
	if len(deployment.Spec.Template.Spec.Containers) == 0 ||
		!strings.HasSuffix(deployment.Spec.Template.Spec.Containers[0].Image, ":1.1.0") {
		return nil
	}

	list := &neo4jv1.Neo4jList{}
	if err := c.List(ctx, list); err != nil {
		return fmt.Errorf("list Neo4j resources: %w", err)
	}
	for i := range list.Items {
		neo4j := &list.Items[i]
		if neo4j.Spec.Trust != nil && neo4j.Spec.Trust.Enabled {
			return fmt.Errorf(
				"upgrading the Neo4j operator from 1.1.0 to 1.2.0 re-renders TLS mounts and restarts Neo4j %s/%s; "+
					"approve the one-time migration and retry with operator.allowTLSMountMigrationRestart=true",
				neo4j.Namespace, neo4j.Name,
			)
		}
	}
	return nil
}
