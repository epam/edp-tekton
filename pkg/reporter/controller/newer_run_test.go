package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tektonpipelineApi "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/reporter"
)

const (
	olderRunName = "review-my-app-older"
	newerRunName = "review-my-app-newer"
)

func reviewRun(name string, createdAfter time.Duration) *tektonpipelineApi.PipelineRun {
	pipelineRun := newPipelineRun()
	pipelineRun.Name = name
	pipelineRun.CreationTimestamp = metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(createdAfter))

	return pipelineRun
}

func runRequest(name string) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "krci", Name: name}}
}

func TestReconcileRetryOfOlderRunKeepsReportOfNewerRun(t *testing.T) {
	t.Parallel()

	for _, provider := range []string{
		codebaseApi.GitProviderGithub, codebaseApi.GitProviderGitlab, codebaseApi.GitProviderBitbucket,
	} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()

			objects := append(gitObjects(), reviewRun(olderRunName, 0), reviewRun(newerRunName, time.Minute), newTaskRun())

			for _, object := range objects {
				if gitServer, ok := object.(*codebaseApi.GitServer); ok {
					setGitProvider(&gitServer.Spec, provider)
				}
			}

			running := duckv1.Conditions{{Type: apis.ConditionSucceeded, Status: corev1.ConditionUnknown}}
			finished := reviewRun(newerRunName, 0).Status.Conditions

			client := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(objects...).Build()

			newer := &tektonpipelineApi.PipelineRun{}
			require.NoError(t, client.Get(ctx, runRequest(newerRunName).NamespacedName, newer))
			newer.Status.Conditions = running
			require.NoError(t, client.Update(ctx, newer))

			gitProvider := &fakeProvider{err: errors.New("401 Bad credentials")}
			r := newReconciler(t, client, gitProvider, nil)

			_, err := r.Reconcile(ctx, runRequest(olderRunName))
			require.ErrorContains(t, err, "401 Bad credentials")

			newer.Status.Conditions = finished
			require.NoError(t, client.Update(ctx, newer))

			_, err = r.Reconcile(ctx, runRequest(newerRunName))
			require.ErrorContains(t, err, "401 Bad credentials")

			gitProvider.err = nil

			_, err = r.Reconcile(ctx, runRequest(newerRunName))
			require.NoError(t, err)

			_, err = r.Reconcile(ctx, runRequest(olderRunName))
			require.NoError(t, err)

			require.Len(t, gitProvider.comments, 1)
			assert.Contains(t, gitProvider.comments[0].Body, newerRunName)

			older := &tektonpipelineApi.PipelineRun{}
			require.NoError(t, client.Get(ctx, runRequest(olderRunName).NamespacedName, older))
			assert.Equal(t, reportSkipped, older.Annotations[reporter.ReportedAnnotation])
		})
	}
}

func TestReconcileNewCommentStrategyPublishesEachRun(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	objects := append(gitObjects(), reviewRun(olderRunName, 0), reviewRun(newerRunName, time.Minute), newTaskRun())
	client := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(objects...).Build()
	gitProvider := &fakeProvider{}
	r := newReconciler(t, client, gitProvider,
		&reporter.Config{TailLines: 100, CommentStrategy: reporter.CommentStrategyNew})

	for _, name := range []string{newerRunName, olderRunName} {
		_, err := r.Reconcile(ctx, runRequest(name))
		require.NoError(t, err)
	}

	require.Len(t, gitProvider.comments, 2)
	assert.Contains(t, gitProvider.comments[0].Body, newerRunName)
	assert.Contains(t, gitProvider.comments[1].Body, olderRunName)

	older := &tektonpipelineApi.PipelineRun{}
	require.NoError(t, client.Get(ctx, runRequest(olderRunName).NamespacedName, older))
	assert.Equal(t, reportPublished, older.Annotations[reporter.ReportedAnnotation])
}

func TestReconcilePublishesWhenNoNewerRunHasAReport(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(other *tektonpipelineApi.PipelineRun)
	}{
		{"the other run is older", func(other *tektonpipelineApi.PipelineRun) {
			other.CreationTimestamp = metav1.NewTime(other.CreationTimestamp.Add(-time.Hour))
		}},
		{"the newer run is not finished", func(other *tektonpipelineApi.PipelineRun) {
			other.Status.Conditions = duckv1.Conditions{{Type: apis.ConditionSucceeded, Status: corev1.ConditionUnknown}}
		}},
		{"the newer run is cancelled", func(other *tektonpipelineApi.PipelineRun) {
			other.Spec.Status = tektonpipelineApi.PipelineRunSpecStatusCancelledRunFinally
		}},
		{"the newer run is of another pull request", func(other *tektonpipelineApi.PipelineRun) {
			other.Labels[reporter.ChangeNumberLabel] = "8"
		}},
		{"the newer run is of another codebase", func(other *tektonpipelineApi.PipelineRun) {
			other.Labels[codebaseApi.CodebaseLabel] = "other-app"
		}},
		{"the newer run is a build", func(other *tektonpipelineApi.PipelineRun) {
			other.Labels[reporter.PipelineTypeLabel] = "build"
		}},
		{"the newer run is in another namespace", func(other *tektonpipelineApi.PipelineRun) {
			other.Namespace = "other"
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			other := reviewRun(newerRunName, time.Minute)
			tt.mutate(other)

			objects := append(gitObjects(), reviewRun(olderRunName, 0), other, newTaskRun())
			client := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(objects...).Build()
			gitProvider := &fakeProvider{}

			_, err := newReconciler(t, client, gitProvider, nil).Reconcile(context.Background(), runRequest(olderRunName))
			require.NoError(t, err)

			require.Len(t, gitProvider.comments, 1)
			assert.Contains(t, gitProvider.comments[0].Body, olderRunName)
		})
	}
}
