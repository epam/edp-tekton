package interceptor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	tektonpipelineApi "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlCache "sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"
)

const cacheWarningDelay = 30 * time.Second

// An object can be newer than the cache, so each miss is read from the API server. CodebaseBranches and lists
// of all Codebases are not cached: such a list can lack a new object without being empty.
type cachedClient struct {
	ctrlClient.Client
	cache  ctrlCache.Cache
	filled atomic.Bool
}

func CacheOptions(scheme *runtime.Scheme, namespace string) ctrlCache.Options {
	return ctrlCache.Options{
		Scheme:            scheme,
		DefaultNamespaces: map[string]ctrlCache.Config{namespace: {}},
		DefaultTransform:  dropUnusedMetadata,
		// Without it, a read of another kind starts an informer that the role does not permit.
		ReaderFailOnMissingInformer: true,
	}
}

// The last applied configuration of a Pipeline holds the whole Pipeline.
func dropUnusedMetadata(object any) (any, error) {
	if metadata, err := meta.Accessor(object); err == nil {
		metadata.SetManagedFields(nil)
		delete(metadata.GetAnnotations(), corev1.LastAppliedConfigAnnotation)
	}

	return object, nil
}

// NewCachedClient does not wait for the cache. Until it is filled, the client reads from the API server.
func NewCachedClient(
	ctx context.Context,
	log *zap.SugaredLogger,
	client ctrlClient.Client,
	cache ctrlCache.Cache,
) ctrlClient.Client {
	c := &cachedClient{Client: client, cache: cache}

	go func() {
		// Without the permission to list or watch, the cache tries again and gives no error.
		warning := time.AfterFunc(cacheWarningDelay, func() {
			log.Warnf("The cache is not filled after %s: reading each object from the API server", cacheWarningDelay)
		})
		defer warning.Stop()

		if err := c.fill(ctx); err != nil {
			log.Errorf("Reading each object from the API server: %s", err)

			return
		}

		log.Info("The cache is filled")
	}()

	return c
}

func (c *cachedClient) fill(ctx context.Context) error {
	for _, object := range []ctrlClient.Object{
		&codebaseApi.Codebase{}, &codebaseApi.GitServer{}, pipelineMetadata(),
	} {
		if _, err := c.cache.GetInformer(ctx, object); err != nil {
			return fmt.Errorf("failed to add %T to the cache: %w", object, err)
		}
	}

	ctx, stop := context.WithCancel(ctx)
	stopped := make(chan error, 1)

	go func() {
		defer stop()

		stopped <- c.cache.Start(ctx)
	}()

	if !c.cache.WaitForCacheSync(ctx) {
		return errors.Join(errors.New("the cache stopped before it was filled"), <-stopped)
	}

	c.filled.Store(true)

	return nil
}

func (c *cachedClient) Get(
	ctx context.Context, key ctrlClient.ObjectKey, object ctrlClient.Object, opts ...ctrlClient.GetOption,
) error {
	if c.filled.Load() && c.cache.Get(ctx, key, object, opts...) == nil {
		return nil
	}

	return c.Client.Get(ctx, key, object, opts...)
}

func (c *cachedClient) List(ctx context.Context, list ctrlClient.ObjectList, opts ...ctrlClient.ListOption) error {
	codebases, ok := list.(*codebaseApi.CodebaseList)
	if ok && c.filled.Load() && (&ctrlClient.ListOptions{}).ApplyOptions(opts).LabelSelector != nil {
		if err := c.cache.List(ctx, codebases, opts...); err == nil && len(codebases.Items) > 0 {
			// The cache has no order. The API server sorts by name.
			slices.SortFunc(codebases.Items, func(a, b codebaseApi.Codebase) int {
				return strings.Compare(a.Name, b.Name)
			})

			return nil
		}
	}

	return c.Client.List(ctx, list, opts...)
}

func pipelineMetadata() *metav1.PartialObjectMetadata {
	pipeline := &metav1.PartialObjectMetadata{}
	pipeline.SetGroupVersionKind(tektonpipelineApi.SchemeGroupVersion.WithKind("Pipeline"))

	return pipeline
}
