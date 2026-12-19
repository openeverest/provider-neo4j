package main

import (
	"context"
	"testing"

	neo4jv1 "github.com/neo4j/neo4j-kubernetes-operator/src/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestCheckOperatorTLSMigrationRestartWithClient(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		image   string
		tls     bool
		blocked bool
	}{
		"blocks 1.1 TLS instances": {
			image: "ghcr.io/neo4j-partners/neo4j-kubernetes-operator:1.1.0", tls: true, blocked: true,
		},
		"allows TLS-disabled instances": {
			image: "ghcr.io/neo4j-partners/neo4j-kubernetes-operator:1.1.0",
		},
		"allows an operator already on 1.2": {
			image: "ghcr.io/neo4j-partners/neo4j-kubernetes-operator:1.2.0", tls: true,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			scheme := runtime.NewScheme()
			require.NoError(t, appsv1.AddToScheme(scheme))
			require.NoError(t, neo4jv1.AddToScheme(scheme))
			objects := []runtime.Object{
				&appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{Name: "neo4j-operator-controller-manager", Namespace: "provider-system"},
					Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{Image: tt.image}}},
					}},
				},
				&neo4jv1.Neo4j{
					ObjectMeta: metav1.ObjectMeta{Name: "graph", Namespace: "db"},
					Spec:       neo4jv1.Neo4jSpec{Trust: &neo4jv1.TrustSpec{Enabled: tt.tls}},
				},
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...).Build()

			err := checkOperatorTLSMigrationRestartWithClient(context.Background(), c, "provider-system")
			if tt.blocked {
				assert.ErrorContains(t, err, "allowTLSMountMigrationRestart=true")
			} else {
				assert.NoError(t, err)
			}
		})
	}
}
