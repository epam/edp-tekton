package controller

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tektonpipelineApi "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/epam/edp-tekton/pkg/reporter"
	providerTypes "github.com/epam/edp-tekton/pkg/reporter/provider/types"
)

// hangingProvider answers only when the context ends.
type hangingProvider struct {
	published bool
}

func (p *hangingProvider) UpsertComment(
	ctx context.Context,
	_ providerTypes.PullRequestRef,
	_ providerTypes.Comment,
) error {
	<-ctx.Done()

	if p.published {
		return &providerTypes.CleanupError{Err: ctx.Err()}
	}

	return ctx.Err()
}

func TestReconcileEndsTheCallOfAHangingProvider(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		published    bool
		wantErr      error
		wantReported string
	}{
		"before the report is published": {
			wantErr: context.DeadlineExceeded,
		},
		"in the cleanup of stale reports": {
			published:    true,
			wantReported: reportPublished,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				client := fake.NewClientBuilder().WithScheme(newScheme(t)).
					WithObjects(append(gitObjects(), newPipelineRun(), newTaskRun())...).Build()
				r := newReconciler(t, client, &hangingProvider{published: tt.published}, nil)

				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()

				start := time.Now()
				_, err := r.Reconcile(ctx, reconcileRequest())

				require.ErrorIs(t, err, tt.wantErr)
				assert.Equal(t, 2*time.Minute, time.Since(start))

				pipelineRun := &tektonpipelineApi.PipelineRun{}
				require.NoError(t, client.Get(t.Context(), reconcileRequest().NamespacedName, pipelineRun))
				assert.Equal(t, tt.wantReported, pipelineRun.Annotations[reporter.ReportedAnnotation])
			})
		})
	}
}

func TestReconcileDoesNotRetryACommentListAboveTheLimit(t *testing.T) {
	t.Parallel()

	limitErr := fmt.Errorf("failed to list comments: %w: 50 pages", providerTypes.ErrCommentListLimit)

	tests := map[string]struct {
		err          error
		wantReported string
	}{
		"before the report is published":  {err: limitErr, wantReported: reportSkipped},
		"in the cleanup of stale reports": {err: &providerTypes.CleanupError{Err: limitErr}, wantReported: reportPublished},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			client := fake.NewClientBuilder().WithScheme(newScheme(t)).
				WithObjects(append(gitObjects(), newPipelineRun(), newTaskRun())...).Build()

			_, err := newReconciler(t, client, &fakeProvider{err: tt.err}, nil).Reconcile(t.Context(), reconcileRequest())
			require.NoError(t, err)

			pipelineRun := &tektonpipelineApi.PipelineRun{}
			require.NoError(t, client.Get(t.Context(), reconcileRequest().NamespacedName, pipelineRun))
			assert.Equal(t, tt.wantReported, pipelineRun.Annotations[reporter.ReportedAnnotation])
		})
	}
}
