package interceptor

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"
	clientinterceptor "sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestEDPInterceptor_Execute_ReadsOnlyThePipelineOfTheTrigger(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		params        map[string]any
		failingRead   string
		wantReads     []string
		wantAccounts  map[string]any
		wantErrorText string
	}{
		{
			name:         "review event, the build Pipeline cannot be read",
			params:       map[string]any{pipelineTypeParam: pipelineTypeReview},
			failingRead:  testBuildPipeline,
			wantReads:    []string{testReviewPipeline},
			wantAccounts: map[string]any{pipelineTypeBuild: defaultSA, pipelineTypeReview: testReviewSA},
		},
		{
			name:         "build event, the review Pipeline cannot be read",
			params:       map[string]any{pipelineTypeParam: pipelineTypeBuild},
			failingRead:  testReviewPipeline,
			wantReads:    []string{testBuildPipeline},
			wantAccounts: map[string]any{pipelineTypeBuild: testBuildSA, pipelineTypeReview: defaultSA},
		},
		{
			name:          "review event, the review Pipeline cannot be read",
			params:        map[string]any{pipelineTypeParam: pipelineTypeReview},
			failingRead:   testReviewPipeline,
			wantReads:     []string{testReviewPipeline, testReviewPipeline},
			wantErrorText: "failed to read the ServiceAccount of Pipeline review-pipeline: api server unavailable",
		},
		{
			name:          "build event, the build Pipeline cannot be read",
			params:        map[string]any{pipelineTypeParam: pipelineTypeBuild},
			failingRead:   testBuildPipeline,
			wantReads:     []string{testBuildPipeline, testBuildPipeline},
			wantErrorText: "failed to read the ServiceAccount of Pipeline build-pipeline: api server unavailable",
		},
		{
			name:         "no type",
			wantReads:    []string{testBuildPipeline, testReviewPipeline},
			wantAccounts: map[string]any{pipelineTypeBuild: testBuildSA, pipelineTypeReview: testReviewSA},
		},
		{
			name:         "unknown type",
			params:       map[string]any{pipelineTypeParam: "deploy"},
			wantReads:    []string{testBuildPipeline, testReviewPipeline},
			wantAccounts: map[string]any{pipelineTypeBuild: testBuildSA, pipelineTypeReview: testReviewSA},
		},
		{
			name:         "type that is not a string",
			params:       map[string]any{pipelineTypeParam: []string{pipelineTypeBuild}},
			wantReads:    []string{testBuildPipeline, testReviewPipeline},
			wantAccounts: map[string]any{pipelineTypeBuild: testBuildSA, pipelineTypeReview: testReviewSA},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var reads []string

			i, _ := newServiceAccountInterceptor(t,
				clientinterceptor.Funcs{
					Get: func(
						ctx context.Context, c ctrlClient.WithWatch, key ctrlClient.ObjectKey,
						obj ctrlClient.Object, opts ...ctrlClient.GetOption,
					) error {
						reads = append(reads, key.Name)

						if key.Name == tt.failingRead {
							return errors.New("api server unavailable")
						}

						return c.Get(ctx, key, obj, opts...)
					},
				},
				branchWithPipelines(),
				annotatedPipeline(testBuildPipeline, testBuildSA),
				annotatedPipeline(testReviewPipeline, testReviewSA),
			)

			resp := executeGitLabEvent(t, i, tt.params)

			assert.Equal(t, tt.wantReads, reads)

			if tt.wantErrorText != "" {
				assert.False(t, resp.Continue)
				assert.Equal(t, codes.Internal, resp.Status.Code)
				assert.Equal(t, tt.wantErrorText, resp.Status.Message)

				return
			}

			assert.True(t, resp.Continue)
			assert.Equal(t, tt.wantAccounts, resp.Extensions["serviceAccounts"])
		})
	}
}
