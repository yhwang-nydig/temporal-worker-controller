// Unless explicitly stated otherwise all files in this repository are licensed under the MIT License.
//
// This product includes software developed at Datadog (https://www.datadoghq.com/). Copyright 2024 Datadog, Inc.

package k8s_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	temporaliov1alpha1 "github.com/temporalio/temporal-worker-controller/api/v1alpha1"
	"github.com/temporalio/temporal-worker-controller/internal/k8s"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Keep this fixture local so changes to shared test helpers do not alter the
// identity values under test.
func legacyWorkerDeployment() *temporaliov1alpha1.WorkerDeployment {
	return &temporaliov1alpha1.WorkerDeployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "payment-processor",
			Namespace: "staging",
		},
		Spec: temporaliov1alpha1.WorkerDeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "worker",
							Image: "docker.io/temporalio/worker:v1.2.3",
						},
					},
				},
			},
		},
	}
}

func TestWorkerDeploymentIdentityCompatibility(t *testing.T) {
	worker := legacyWorkerDeployment()
	buildID := k8s.ComputeBuildID(worker)

	assert.Equal(t, "v1.2.3-c8cb", buildID)
	assert.Equal(t, "staging/payment-processor", k8s.ComputeWorkerDeploymentName(worker))
	assert.Equal(t,
		"payment-processor-v1-2-3-c8cb",
		k8s.ComputeVersionedDeploymentName(worker.Name, buildID),
	)
	assert.Equal(t,
		map[string]string{
			"temporal.io/deployment-name": "payment-processor",
			"temporal.io/build-id":        "v1.2.3-c8cb",
		},
		k8s.ComputeSelectorLabels(worker.Name, buildID),
	)
}

func TestComputeBuildIDCompatibility(t *testing.T) {
	t.Run("empty image", func(t *testing.T) {
		worker := legacyWorkerDeployment()
		worker.Spec.Template.Spec.Containers[0].Image = ""
		// With no image to derive a prefix from, the build ID is only the
		// pod-template hash (fnv-1a over the JSON-marshaled template,
		// rand.SafeEncodeString'd) — opaque by construction; the literal just
		// must never change for an unchanged template.
		assert.Equal(t, "4444447645", k8s.ComputeBuildID(worker))
	})

	t.Run("custom build ID", func(t *testing.T) {
		worker := legacyWorkerDeployment()
		worker.Spec.WorkerOptions.UnsafeCustomBuildID = "release/2024_01!"
		assert.Equal(t, "release-2024_01", k8s.ComputeBuildID(worker))
	})
}

func TestComputeVersionedDeploymentNameCompatibility(t *testing.T) {
	t.Run("over 47 characters truncates with stable hash", func(t *testing.T) {
		// Long names fall back to trunc(base,10)-trunc(buildID,10)-hash(10),
		// where the suffix is the first 10 hex chars of sha256 over the full
		// untruncated name, and the result is DNS-cleaned (dots become
		// dashes). Existing children keep these names across
		// controller upgrades, so the fallback must stay byte-stable too.
		assert.Equal(t,
			"a-very-lon-v1-2-3-abc-865506c044",
			k8s.ComputeVersionedDeploymentName("a-very-long-worker-deployment-name", "v1.2.3-abcd4567"),
		)
	})
}

func TestSpecHashCompatibility(t *testing.T) {
	worker := legacyWorkerDeployment()

	// Stored as the temporal.io/pod-template-spec-hash annotation; drives
	// rolling updates when unsafeCustomBuildID is pinned. sha256 over the
	// JSON-marshaled pod template.
	assert.Equal(t,
		"1f2326a6dd8d8757a83880bef1270768ca599c7f2ac8ddaf0cd093f18aa446cc",
		k8s.ComputePodTemplateSpecHash(worker.Spec.Template),
	)

	// Stored as the temporal.io/connection-spec-hash annotation; drives
	// rolling updates when the Connection changes.
	assert.Equal(t,
		"0d8a8ce1599f963130fc9e15565fed82093cf0860e2c53697ec4e2aa52211b28",
		k8s.ComputeConnectionSpecHash(temporaliov1alpha1.ConnectionSpec{
			HostPort: "temporal.example.com:7233",
		}),
	)
}

// Pins the full identity surface of a rendered child Deployment: its name,
// labels, selector, identity annotations, and the controller-injected
// environment variables the worker SDK boots from. Deployment selectors are
// immutable and pods read TEMPORAL_DEPLOYMENT_NAME / TEMPORAL_WORKER_BUILD_ID
// verbatim, so none of these may change for an unchanged spec.
func TestRenderedDeploymentIdentityCompatibility(t *testing.T) {
	worker := legacyWorkerDeployment()
	buildID := k8s.ComputeBuildID(worker)

	deployment := k8s.NewDeploymentWithOwnerRef(
		&metav1.TypeMeta{APIVersion: "temporal.io/v1alpha1", Kind: "WorkerDeployment"},
		&worker.ObjectMeta,
		&worker.Spec,
		k8s.ComputeWorkerDeploymentName(worker),
		buildID,
		temporaliov1alpha1.ConnectionSpec{HostPort: "temporal.example.com:7233"},
	)

	assert.Equal(t, "payment-processor-v1-2-3-c8cb", deployment.Name)
	assert.Equal(t, "staging", deployment.Namespace)

	wantSelector := map[string]string{
		"temporal.io/deployment-name": "payment-processor",
		"temporal.io/build-id":        "v1.2.3-c8cb",
	}
	assert.Equal(t, wantSelector, deployment.Spec.Selector.MatchLabels)
	assert.Equal(t, wantSelector, deployment.Spec.Template.Labels)

	assert.Equal(t, map[string]string{
		"temporal.io/connection-spec-hash":   "0d8a8ce1599f963130fc9e15565fed82093cf0860e2c53697ec4e2aa52211b28",
		"temporal.io/pod-template-spec-hash": "1f2326a6dd8d8757a83880bef1270768ca599c7f2ac8ddaf0cd093f18aa446cc",
	}, deployment.Spec.Template.Annotations)

	var envs = map[string]string{}
	for _, env := range deployment.Spec.Template.Spec.Containers[0].Env {
		envs[env.Name] = env.Value
	}
	assert.Equal(t, map[string]string{
		"TEMPORAL_ADDRESS":         "temporal.example.com:7233",
		"TEMPORAL_NAMESPACE":       "",
		"TEMPORAL_DEPLOYMENT_NAME": "staging/payment-processor",
		"TEMPORAL_WORKER_BUILD_ID": "v1.2.3-c8cb",
	}, envs)
}
