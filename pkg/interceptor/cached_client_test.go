package interceptor

import (
	"context"
	"errors"
	"slices"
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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	ctrlCache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	clientinterceptor "sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"
	"github.com/epam/edp-codebase-operator/v2/pkg/util/gitpathlabel"

	"github.com/epam/edp-tekton/pkg/event_processor/gitlab"
)

type fakeCache struct {
	*informertest.FakeInformers
	reader ctrlClient.Reader
	err    error
}

// FakeInformers has no informer for metadata.
func (c *fakeCache) GetInformer(
	ctx context.Context, obj ctrlClient.Object, opts ...ctrlCache.InformerGetOption,
) (ctrlCache.Informer, error) {
	if _, ok := obj.(*metav1.PartialObjectMetadata); ok {
		return nil, nil
	}

	return c.FakeInformers.GetInformer(ctx, obj, opts...)
}

func (c *fakeCache) Get(
	ctx context.Context, key ctrlClient.ObjectKey, obj ctrlClient.Object, opts ...ctrlClient.GetOption,
) error {
	if c.err != nil {
		return c.err
	}

	return c.reader.Get(ctx, key, obj, opts...)
}

func (c *fakeCache) List(ctx context.Context, list ctrlClient.ObjectList, opts ...ctrlClient.ListOption) error {
	if c.err != nil {
		return c.err
	}

	return c.reader.List(ctx, list, opts...)
}

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, codebaseApi.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, tektonpipelineApi.AddToScheme(scheme))

	return scheme
}

func TestCachedClient_EventReadsFromTheAPIServer(t *testing.T) {
	t.Parallel()

	const (
		branches  = "list *v1.CodebaseBranchList"
		codebases = "list *v1.CodebaseList"
		gitServer = "get git-server"
		secret    = "get ci-git-server"
		pipeline  = "get " + testReviewPipeline
	)

	gitServerObject := webhookTestGitServer(codebaseApi.GitProviderGitlab)
	cachedObjects := append(
		extensionTestObjects(gitServerObject, "/org/repo"), annotatedPipeline(testReviewPipeline, testReviewSA))
	objects := append(slices.Clone(cachedObjects), extensionTestSecret("ci-git-server"))

	for _, object := range objects {
		switch object := object.(type) {
		case *codebaseApi.Codebase:
			object.Labels = map[string]string{codebaseApi.GitUrlPathHashLabel: gitpathlabel.Hash("/org/repo")}
		case *codebaseApi.CodebaseBranch:
			object.Spec.Pipelines = map[string]string{pipelineTypeReview: testReviewPipeline}
		}
	}

	tests := []struct {
		name   string
		cached []ctrlClient.Object
		err    error
		want   []string
	}{
		{name: "filled cache", cached: cachedObjects, want: []string{secret, branches}},
		{name: "objects that are newer than the cache", want: []string{codebases, gitServer, secret, branches, pipeline}},
		{
			name:   "cache with an error",
			cached: cachedObjects,
			err:    errors.New("no informer"),
			want:   []string{codebases, gitServer, secret, branches, pipeline},
		},
	}

	for _, tt := range tests {
		// Not parallel: the fake clients write into the shared objects.
		t.Run(tt.name, func(t *testing.T) {
			var reads []string

			scheme := newTestScheme(t)
			live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(
				clientinterceptor.Funcs{
					Get: func(
						ctx context.Context, c ctrlClient.WithWatch, key ctrlClient.ObjectKey,
						obj ctrlClient.Object, opts ...ctrlClient.GetOption,
					) error {
						reads = append(reads, "get "+key.Name)

						return c.Get(ctx, key, obj, opts...)
					},
					List: func(
						ctx context.Context, c ctrlClient.WithWatch, list ctrlClient.ObjectList, opts ...ctrlClient.ListOption,
					) error {
						if _, ok := list.(*codebaseApi.CodebaseList); ok {
							reads = append(reads, codebases)
						} else {
							reads = append(reads, branches)
						}

						return c.List(ctx, list, opts...)
					},
				}).Build()
			cache := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tt.cached...).Build()

			log := zap.NewNop().Sugar()
			client := NewCachedClient(t.Context(), log, live, &fakeCache{
				FakeInformers: &informertest.FakeInformers{Scheme: scheme}, reader: cache, err: tt.err,
			})

			require.Eventually(t, client.(*cachedClient).filled.Load, time.Second, time.Millisecond)

			i := NewEDPInterceptor(client, nil, gitlab.NewEventProcessor(client, log), nil, nil, log)

			resp := i.Process(t.Context(), &triggersv1.InterceptorRequest{
				Body: `{"project": {"path_with_namespace": "org/repo"}, "object_attributes": {"target_branch": "master"}}`,
				Header: map[string][]string{
					"X-Gitlab-Event": {"Merge Request Hook"}, "X-Gitlab-Token": {extensionTestWebhookSecret},
				},
				Context:           &triggersv1.TriggerContext{TriggerID: "namespace/default/triggers/name"},
				InterceptorParams: map[string]any{pipelineTypeParam: pipelineTypeReview},
			})

			require.True(t, resp.Continue, "status: %+v", resp.Status)
			assert.Equal(t, map[string]string{pipelineTypeBuild: defaultSA, pipelineTypeReview: testReviewSA},
				resp.Extensions["serviceAccounts"])
			assert.Equal(t, tt.want, reads)
		})
	}
}

func TestNewCachedClient_ReadsFromTheAPIServerWithoutAFilledCache(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		informers informertest.FakeInformers
		wantLog   string
	}{
		"the cache is not filled": {
			informers: informertest.FakeInformers{Synced: ptr.To(false)},
			wantLog:   "Reading each object from the API server: the cache stopped before it was filled",
		},
		"no informer": {
			informers: informertest.FakeInformers{Error: errors.New("no informer")},
			wantLog:   "Reading each object from the API server: failed to add *v1.Codebase to the cache: no informer",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tt.informers.Scheme = newTestScheme(t)
			core, logs := observer.New(zapcore.ErrorLevel)
			gitServer := webhookTestGitServer(codebaseApi.GitProviderGitlab)

			// The cache has no reader: a read from it panics.
			client := NewCachedClient(
				t.Context(),
				zap.New(core).Sugar(),
				fake.NewClientBuilder().WithScheme(tt.informers.Scheme).WithObjects(gitServer).Build(),
				&fakeCache{FakeInformers: &tt.informers},
			)

			require.Eventually(t, func() bool { return logs.Len() == 1 }, time.Second, time.Millisecond)
			assert.Equal(t, tt.wantLog, logs.All()[0].Message)

			require.NoError(t, client.Get(
				t.Context(), ctrlClient.ObjectKeyFromObject(gitServer), &codebaseApi.GitServer{}))
			require.NoError(t, client.List(
				t.Context(), &codebaseApi.CodebaseList{}, ctrlClient.MatchingLabels{"a": "b"}))
		})
	}
}

type waitingCache struct {
	*fakeCache
}

func (waitingCache) Start(ctx context.Context) error {
	<-ctx.Done()

	return nil
}

func (waitingCache) WaitForCacheSync(ctx context.Context) bool {
	<-ctx.Done()

	return false
}

func TestNewCachedClient_WarnsWhenTheCacheIsNotFilled(t *testing.T) {
	t.Parallel()

	scheme := newTestScheme(t)

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		core, logs := observer.New(zapcore.WarnLevel)

		NewCachedClient(ctx, zap.New(core).Sugar(), fake.NewClientBuilder().WithScheme(scheme).Build(),
			waitingCache{&fakeCache{FakeInformers: &informertest.FakeInformers{Scheme: scheme}}})

		time.Sleep(cacheWarningDelay - time.Second)
		synctest.Wait()
		assert.Zero(t, logs.Len())

		time.Sleep(time.Second)
		synctest.Wait()

		messages := logs.TakeAll()
		require.Len(t, messages, 1)
		assert.Equal(t,
			"The cache is not filled after 30s: reading each object from the API server", messages[0].Message)

		cancel()
		synctest.Wait()
	})
}

func TestCacheOptions(t *testing.T) {
	t.Parallel()

	options := CacheOptions(newTestScheme(t), "krci")

	assert.Equal(t, map[string]ctrlCache.Config{"krci": {}}, options.DefaultNamespaces)
	assert.True(t, options.ReaderFailOnMissingInformer)

	pipeline := annotatedPipeline(testReviewPipeline, testReviewSA)
	pipeline.Annotations[corev1.LastAppliedConfigAnnotation] = "{}"
	pipeline.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "helm"}}

	got, err := options.DefaultTransform(pipeline)

	require.NoError(t, err)
	assert.Equal(t, annotatedPipeline(testReviewPipeline, testReviewSA), got)

	unknown, err := options.DefaultTransform("not an object")

	require.NoError(t, err)
	assert.Equal(t, "not an object", unknown)
}

func TestCachedClient_ListCodebases(t *testing.T) {
	t.Parallel()

	const label = "app.example.com/path"

	codebase := func(name string, labels map[string]string) *codebaseApi.Codebase {
		return &codebaseApi.Codebase{ObjectMeta: metav1.ObjectMeta{Namespace: "krci", Name: name, Labels: labels}}
	}
	labels := map[string]string{label: "one"}
	names := func(list *codebaseApi.CodebaseList) []string {
		result := make([]string, len(list.Items))
		for i := range list.Items {
			result[i] = list.Items[i].Name
		}

		return result
	}

	scheme := newTestScheme(t)
	client := &cachedClient{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			codebase("a", labels), codebase("b", labels), codebase("new", nil)).Build(),
		// An informer cache returns the objects in a random order.
		cache: &fakeCache{reader: fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(clientinterceptor.Funcs{
			List: func(
				_ context.Context, _ ctrlClient.WithWatch, list ctrlClient.ObjectList, _ ...ctrlClient.ListOption,
			) error {
				list.(*codebaseApi.CodebaseList).Items = []codebaseApi.Codebase{*codebase("b", labels), *codebase("a", labels)}

				return nil
			},
		}).Build()},
	}
	client.filled.Store(true)

	labeled, all := &codebaseApi.CodebaseList{}, &codebaseApi.CodebaseList{}
	require.NoError(t, client.List(t.Context(), labeled, ctrlClient.MatchingLabels(labels)))
	require.NoError(t, client.List(t.Context(), all, ctrlClient.InNamespace("krci")))

	assert.Equal(t, []string{"a", "b"}, names(labeled))
	assert.Equal(t, []string{"a", "b", "new"}, names(all))
}
