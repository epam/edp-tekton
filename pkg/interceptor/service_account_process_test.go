package interceptor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tektonpipelineApi "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	triggersv1 "github.com/tektoncd/triggers/pkg/apis/triggers/v1beta1"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	clientinterceptor "sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor"
	"github.com/epam/edp-tekton/pkg/event_processor/mocks"
	"github.com/epam/edp-tekton/pkg/reporter/provider/types"
)

const (
	testBuildPipeline  = "build-pipeline"
	testReviewPipeline = "review-pipeline"
	testBuildSA        = "build-sa"
	testReviewSA       = "review-sa"
)

type hangingStatusSetter struct{}

func (hangingStatusSetter) SetCommitStatus(ctx context.Context, _ types.CommitRef, _ types.CommitStatus) error {
	<-ctx.Done()

	return ctx.Err()
}

func annotatedPipeline(name, serviceAccount string) *tektonpipelineApi.Pipeline {
	return &tektonpipelineApi.Pipeline{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   "default",
			Name:        name,
			Annotations: map[string]string{serviceAccountAnnotation: serviceAccount},
		},
	}
}

func branchWithPipelines() *codebaseApi.CodebaseBranch {
	branch := reviewBranch("demo-master", "master")
	branch.Spec.Pipelines = map[string]string{
		pipelineTypeBuild:  testBuildPipeline,
		pipelineTypeReview: testReviewPipeline,
	}

	return branch
}

// The fake client ignores the context. A real API call fails when the context is done.
func getUnlessDone(
	ctx context.Context, c ctrlClient.WithWatch, key ctrlClient.ObjectKey,
	obj ctrlClient.Object, opts ...ctrlClient.GetOption,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	return c.Get(ctx, key, obj, opts...)
}

func newServiceAccountInterceptor(
	t *testing.T, funcs clientinterceptor.Funcs, objects ...ctrlClient.Object,
) (*EDPInterceptor, *observer.ObservedLogs) {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, codebaseApi.AddToScheme(scheme))
	require.NoError(t, tektonpipelineApi.AddToScheme(scheme))

	core, logs := observer.New(zapcore.InfoLevel)

	i := NewEDPInterceptor(
		fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(funcs).Build(),
		&mocks.Processor{},
		processorReturning(newQueuedStatusEvent(codebaseApi.GitProviderGitlab)),
		&mocks.Processor{},
		&mocks.Processor{},
		zap.New(core).Sugar(),
	)

	return i, logs
}

func executeGitLabEvent(t *testing.T, i *EDPInterceptor, params map[string]any) *triggersv1.InterceptorResponse {
	t.Helper()

	body, err := json.Marshal(&triggersv1.InterceptorRequest{
		Body:              "{}",
		Header:            map[string][]string{"X-Gitlab-Event": {"Merge Request Hook"}},
		Context:           &triggersv1.TriggerContext{EventID: testEventID, TriggerID: testTriggerID},
		InterceptorParams: params,
	})
	require.NoError(t, err)

	respBytes, err := i.Execute(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", bytes.NewReader(body)))
	require.NoError(t, err)

	resp := &triggersv1.InterceptorResponse{}
	require.NoError(t, json.Unmarshal(respBytes, resp))

	return resp
}

// The interceptor is made outside the synctest bubble: the goroutine of its LRU cache does not end.
func TestEDPInterceptor_Execute_SlowBestEffortStepsKeepServiceAccount(t *testing.T) {
	t.Parallel()

	i, _ := newServiceAccountInterceptor(t,
		clientinterceptor.Funcs{
			Get: getUnlessDone,
			List: func(
				ctx context.Context, c ctrlClient.WithWatch, list ctrlClient.ObjectList, opts ...ctrlClient.ListOption,
			) error {
				if _, ok := list.(*tektonpipelineApi.PipelineRunList); ok {
					<-ctx.Done()

					return ctx.Err()
				}

				return c.List(ctx, list, opts...)
			},
		},
		branchWithPipelines(),
		annotatedPipeline(testBuildPipeline, testBuildSA),
		annotatedPipeline(testReviewPipeline, testReviewSA),
	)
	i.statusSetterFactory = func(string, string, string) (types.CommitStatusSetter, error) {
		return hangingStatusSetter{}, nil
	}

	synctest.Test(t, func(t *testing.T) {
		resp := executeGitLabEvent(t, i, map[string]any{
			cancelInProgressParam:      true,
			queuedStatusReportingParam: true,
		})

		assert.True(t, resp.Continue)
		assert.Equal(t,
			map[string]any{pipelineTypeBuild: testBuildSA, pipelineTypeReview: testReviewSA},
			resp.Extensions["serviceAccounts"])
	})
}

func TestEDPInterceptor_Execute_RefusesEventWhenPipelineReadFails(t *testing.T) {
	t.Parallel()

	statusSetter := &fakeStatusSetter{}
	running := &tektonpipelineApi.PipelineRun{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "running",
			Labels: map[string]string{
				codebaseApi.CodebaseLabel: "demo",
				pipelineTypeLabel:         pipelineTypeReview,
				changeNumberLabel:         "1",
			},
		},
	}

	i, logs := newServiceAccountInterceptor(t,
		clientinterceptor.Funcs{
			Get: func(
				ctx context.Context, c ctrlClient.WithWatch, key ctrlClient.ObjectKey,
				obj ctrlClient.Object, opts ...ctrlClient.GetOption,
			) error {
				if key.Name == testBuildPipeline {
					return errors.New("api server unavailable")
				}

				return c.Get(ctx, key, obj, opts...)
			},
		},
		branchWithPipelines(),
		annotatedPipeline(testBuildPipeline, testBuildSA),
		annotatedPipeline(testReviewPipeline, testReviewSA),
		running,
	)
	i.statusSetterFactory = func(string, string, string) (types.CommitStatusSetter, error) {
		return statusSetter, nil
	}

	resp := executeGitLabEvent(t, i, map[string]any{
		cancelInProgressParam:      true,
		queuedStatusReportingParam: true,
	})

	assert.False(t, resp.Continue)
	assert.Empty(t, resp.Extensions)
	assert.Equal(t, codes.Internal, resp.Status.Code)
	assert.Contains(t, resp.Status.Message, testBuildPipeline)
	assert.Contains(t, resp.Status.Message, "api server unavailable")
	assert.Zero(t, statusSetter.calls, "a refused event must not leave a queued status")

	require.NoError(t, i.client.Get(t.Context(), ctrlClient.ObjectKeyFromObject(running), running))
	assert.Empty(t, running.Spec.Status, "a refused event must not cancel the running review")

	entries := logs.FilterLevelExact(zapcore.ErrorLevel).All()
	require.Len(t, entries, 1)
	assert.Contains(t, entries[0].ContextMap()["error"], testBuildPipeline)
	assert.Contains(t, entries[0].ContextMap()["error"], "api server unavailable")
}

func TestEDPInterceptor_Execute_RefusesEventWhenPipelineReadIsForbidden(t *testing.T) {
	t.Parallel()

	i, logs := newServiceAccountInterceptor(t,
		clientinterceptor.Funcs{
			Get: func(
				_ context.Context, _ ctrlClient.WithWatch, key ctrlClient.ObjectKey,
				_ ctrlClient.Object, _ ...ctrlClient.GetOption,
			) error {
				return apierrors.NewForbidden(
					tektonpipelineApi.Resource("pipelines"), key.Name, errors.New("no RBAC rule"))
			},
		},
		branchWithPipelines(),
	)

	synctest.Test(t, func(t *testing.T) {
		assert.False(t, executeGitLabEvent(t, i, nil).Continue)
	})

	entries := logs.FilterLevelExact(zapcore.ErrorLevel).All()
	require.Len(t, entries, 1)
	assert.Contains(t, entries[0].ContextMap()["error"], "forbidden")
	assert.Contains(t, entries[0].ContextMap()["error"], testBuildPipeline)
}

func TestEDPInterceptor_Execute_ReadsPipelineAgainAfterError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		firstRead func(ctx context.Context) error
	}{
		{
			name:      "the first read returns an error",
			firstRead: func(context.Context) error { return errors.New("api server unavailable") },
		},
		{
			name: "the first read gets no answer",
			firstRead: func(ctx context.Context) error {
				<-ctx.Done()

				return ctx.Err()
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buildReads atomic.Int32

			i, _ := newServiceAccountInterceptor(t,
				clientinterceptor.Funcs{
					Get: func(
						ctx context.Context, c ctrlClient.WithWatch, key ctrlClient.ObjectKey,
						obj ctrlClient.Object, opts ...ctrlClient.GetOption,
					) error {
						if key.Name == testBuildPipeline && buildReads.Add(1) == 1 {
							return tt.firstRead(ctx)
						}

						return getUnlessDone(ctx, c, key, obj, opts...)
					},
				},
				branchWithPipelines(),
				annotatedPipeline(testBuildPipeline, testBuildSA),
				annotatedPipeline(testReviewPipeline, testReviewSA),
			)

			synctest.Test(t, func(t *testing.T) {
				resp := executeGitLabEvent(t, i, nil)

				assert.True(t, resp.Continue)
				assert.Equal(t,
					map[string]any{pipelineTypeBuild: testBuildSA, pipelineTypeReview: testReviewSA},
					resp.Extensions["serviceAccounts"])
			})
		})
	}
}

func TestEDPInterceptor_Execute_ShortAPIErrorDoesNotRefuseEvent(t *testing.T) {
	t.Parallel()

	var start time.Time

	i, _ := newServiceAccountInterceptor(t,
		clientinterceptor.Funcs{
			Get: func(
				ctx context.Context, c ctrlClient.WithWatch, key ctrlClient.ObjectKey,
				obj ctrlClient.Object, opts ...ctrlClient.GetOption,
			) error {
				if time.Since(start) < 100*time.Millisecond {
					return errors.New("etcdserver: leader changed")
				}

				return getUnlessDone(ctx, c, key, obj, opts...)
			},
		},
		branchWithPipelines(),
		annotatedPipeline(testBuildPipeline, testBuildSA),
		annotatedPipeline(testReviewPipeline, testReviewSA),
	)

	synctest.Test(t, func(t *testing.T) {
		start = time.Now()

		assert.True(t, executeGitLabEvent(t, i, nil).Continue)
	})
}

func TestEDPInterceptor_Process_DoesNotReadPipelineAgainAfterRequestLimit(t *testing.T) {
	t.Parallel()

	var reads atomic.Int32

	i, logs := newServiceAccountInterceptor(t,
		clientinterceptor.Funcs{
			Get: func(
				ctx context.Context, _ ctrlClient.WithWatch, _ ctrlClient.ObjectKey,
				_ ctrlClient.Object, _ ...ctrlClient.GetOption,
			) error {
				reads.Add(1)
				<-ctx.Done()

				return ctx.Err()
			},
		},
		branchWithPipelines(),
	)

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()

		resp := i.Process(ctx, &triggersv1.InterceptorRequest{
			Header:  map[string][]string{"X-Gitlab-Event": {"Merge Request Hook"}},
			Context: &triggersv1.TriggerContext{EventID: testEventID, TriggerID: testTriggerID},
		})

		assert.False(t, resp.Continue)
	})

	assert.EqualValues(t, 1, reads.Load())
	assert.Zero(t, logs.FilterLevelExact(zapcore.WarnLevel).Len())
}

func TestEDPInterceptor_Execute_RefusesEventBeforeRequestLimitWhenPipelineReadHangs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// The number of the reads of the build Pipeline that get no answer.
		hangingBuildReads int32
		wantPipeline      string
	}{
		{name: "each read", hangingBuildReads: 2, wantPipeline: testBuildPipeline},
		{name: "the first build read and each review read", hangingBuildReads: 1, wantPipeline: testReviewPipeline},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buildReads atomic.Int32

			i, logs := newServiceAccountInterceptor(t,
				clientinterceptor.Funcs{
					Get: func(
						ctx context.Context, c ctrlClient.WithWatch, key ctrlClient.ObjectKey,
						obj ctrlClient.Object, opts ...ctrlClient.GetOption,
					) error {
						if key.Name == testBuildPipeline && buildReads.Add(1) > tt.hangingBuildReads {
							return getUnlessDone(ctx, c, key, obj, opts...)
						}

						<-ctx.Done()

						return ctx.Err()
					},
				},
				branchWithPipelines(),
				annotatedPipeline(testBuildPipeline, testBuildSA),
			)

			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				resp := executeGitLabEvent(t, i, nil)

				assert.False(t, resp.Continue)
				assert.LessOrEqual(t, time.Since(start), serviceAccountsTimeout)
			})

			entries := logs.FilterLevelExact(zapcore.ErrorLevel).All()
			require.Len(t, entries, 1)
			assert.Contains(t, entries[0].ContextMap()["error"], tt.wantPipeline)
		})
	}
}

func TestEDPInterceptor_Execute_MissingPipelineGivesDefaultServiceAccount(t *testing.T) {
	t.Parallel()

	i, logs := newServiceAccountInterceptor(t, clientinterceptor.Funcs{}, branchWithPipelines())

	resp := executeGitLabEvent(t, i, nil)

	assert.True(t, resp.Continue)
	assert.Equal(t,
		map[string]any{pipelineTypeBuild: defaultSA, pipelineTypeReview: defaultSA},
		resp.Extensions["serviceAccounts"])
	assert.Zero(t, logs.FilterLevelExact(zapcore.ErrorLevel).Len())
}

func TestEDPInterceptor_Process_RefusedBitbucketUpdateIsNotSkippedOnRedelivery(t *testing.T) {
	t.Parallel()

	i, _ := newServiceAccountInterceptor(t, clientinterceptor.Funcs{},
		branchWithPipelines(),
		annotatedPipeline(testBuildPipeline, testBuildSA),
		annotatedPipeline(testReviewPipeline, testReviewSA),
	)
	i.bitbucketProcessor = bitbucketProcessor(func(eventType string) *event_processor.EventInfo {
		return bitbucketEventInfo(eventType, "sha1", "master")
	})

	request := bitbucketRequest(event_processor.BitbucketEventTypePullRequestUpdated)
	healthy := i.client
	i.client = clientinterceptor.NewClient(healthy.(ctrlClient.WithWatch), clientinterceptor.Funcs{
		Get: func(
			context.Context, ctrlClient.WithWatch, ctrlClient.ObjectKey, ctrlClient.Object, ...ctrlClient.GetOption,
		) error {
			return errors.New("api server unavailable")
		},
	})

	require.False(t, i.Process(t.Context(), request).Continue)

	i.client = healthy

	assert.True(t, i.Process(t.Context(), request).Continue)
}
