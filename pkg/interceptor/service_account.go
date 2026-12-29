package interceptor

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"go.uber.org/zap"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"
)

const (
	// serviceAccountAnnotation on a Tekton Pipeline names the ServiceAccount its
	// PipelineRuns should run as. Absent/empty falls back to the default.
	serviceAccountAnnotation = "app.edp.epam.com/service-account"

	pipelineTypeParam = "pipelineType"
	pipelineTypeBuild = "build"

	defaultSAEnv = "TEKTON_SA_DEFAULT"

	defaultSA = "tekton-unprivileged"

	pipelineReadTimeout    = time.Second
	pipelineReadRetryDelay = 200 * time.Millisecond
	// serviceAccountsTimeout limits all Pipeline reads of an event.
	serviceAccountsTimeout = 2*pipelineReadTimeout + pipelineReadRetryDelay
)

func newDefaultServiceAccount() string {
	if v := os.Getenv(defaultSAEnv); v != "" {
		return v
	}

	return defaultSA
}

// Without the parameter both types count: the webhook event does not tell a build from a review.
func triggeredPipelineTypes(params map[string]any) []string {
	switch pipelineType, _ := params[pipelineTypeParam].(string); pipelineType {
	case pipelineTypeBuild, pipelineTypeReview:
		return []string{pipelineType}
	default:
		return []string{pipelineTypeBuild, pipelineTypeReview}
	}
}

// resolveServiceAccounts returns both "build" and "review" keys: TriggerBindings dereference
// them unconditionally, so a missing key or empty value hard-fails the webhook event.
func (i *EDPInterceptor) resolveServiceAccounts(
	ctx context.Context,
	log *zap.SugaredLogger,
	ns string,
	codebaseBranch *codebaseApi.CodebaseBranch,
	pipelineTypes []string,
) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, serviceAccountsTimeout)
	defer cancel()

	pipelines := getCodeBaseBranchPipelinesOrEmpty(codebaseBranch)
	serviceAccounts := map[string]string{pipelineTypeBuild: i.defaultSA, pipelineTypeReview: i.defaultSA}

	for _, pipelineType := range pipelineTypes {
		serviceAccount, err := i.serviceAccountForPipeline(ctx, log, ns, pipelines[pipelineType])
		if err != nil {
			return nil, err
		}

		serviceAccounts[pipelineType] = serviceAccount
	}

	return serviceAccounts, nil
}

func (i *EDPInterceptor) serviceAccountForPipeline(
	ctx context.Context,
	log *zap.SugaredLogger,
	ns, pipelineName string,
) (string, error) {
	if pipelineName == "" {
		return i.defaultSA, nil
	}

	pipeline, err := i.getPipelineMetadata(ctx, ns, pipelineName)
	if err != nil && !apierrors.IsNotFound(err) {
		select {
		case <-ctx.Done():
		case <-time.After(pipelineReadRetryDelay):
			log.Warnf("Failed to read Pipeline %s, reading it again: %s", pipelineName, err)

			pipeline, err = i.getPipelineMetadata(ctx, ns, pipelineName)
		}
	}

	if apierrors.IsNotFound(err) {
		log.Debugf("Pipeline %s not found, using default ServiceAccount %q", pipelineName, i.defaultSA)

		return i.defaultSA, nil
	}

	if err != nil {
		return "", fmt.Errorf("failed to read the ServiceAccount of Pipeline %s: %w", pipelineName, err)
	}

	if sa := strings.TrimSpace(pipeline.Annotations[serviceAccountAnnotation]); sa != "" {
		return sa, nil
	}

	return i.defaultSA, nil
}

func (i *EDPInterceptor) getPipelineMetadata(
	ctx context.Context,
	ns, name string,
) (*metav1.PartialObjectMetadata, error) {
	ctx, cancel := context.WithTimeout(ctx, pipelineReadTimeout)
	defer cancel()

	// The annotation lives in metadata, so a metadata-only read avoids pulling
	// the full Pipeline spec on every webhook.
	pipeline := pipelineMetadata()

	if err := i.client.Get(ctx, ctrlClient.ObjectKey{Namespace: ns, Name: name}, pipeline); err != nil {
		return nil, err
	}

	return pipeline, nil
}
