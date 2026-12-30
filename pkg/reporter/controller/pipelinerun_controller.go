// Package controller reconciles finished review PipelineRuns and publishes
// their results as pull request comments.
package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	tektonpipelineApi "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	k8sTypes "k8s.io/apimachinery/pkg/types"
	"knative.dev/pkg/apis"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/gitserver"
	"github.com/epam/edp-tekton/pkg/reporter"
	"github.com/epam/edp-tekton/pkg/reporter/collector"
	"github.com/epam/edp-tekton/pkg/reporter/formatter"
	"github.com/epam/edp-tekton/pkg/reporter/provider/types"
	"github.com/epam/edp-tekton/pkg/reporter/secretmask"
)

// publishTimeout limits one UpsertComment call: the pages of the comment list, the retries and the deletes.
// The controller has one worker, so a call that does not end stops all reports.
const publishTimeout = 2 * time.Minute

// ProviderFactory builds a git provider client; injectable for tests.
type ProviderFactory func(gitProvider, apiURL, token string) (types.Provider, error)

// PipelineRunReconciler publishes finished review PipelineRun results to pull requests.
type PipelineRunReconciler struct {
	// client is the cached client, backed by the label-filtered PipelineRun watch.
	client ctrlClient.Client
	// reader performs direct (uncached) reads: TaskRuns, Secrets, Codebases and
	// GitServers (no watches on those types), plus the authoritative PipelineRun
	// re-read before publishing.
	reader      ctrlClient.Reader
	gitServers  *gitserver.Resolver
	collector   *collector.Collector
	formatter   *formatter.Formatter
	newProvider ProviderFactory
	config      *reporter.Config
}

// NewPipelineRunReconciler creates the reconciler.
func NewPipelineRunReconciler(
	client ctrlClient.Client,
	reader ctrlClient.Reader,
	logCollector *collector.Collector,
	commentFormatter *formatter.Formatter,
	newProvider ProviderFactory,
	config *reporter.Config,
) *PipelineRunReconciler {
	return &PipelineRunReconciler{
		client:      client,
		reader:      reader,
		gitServers:  gitserver.NewResolver(reader, nil),
		collector:   logCollector,
		formatter:   commentFormatter,
		newProvider: newProvider,
		config:      config,
	}
}

// permanentError marks failures that will not resolve on retry, so the
// reconciler logs them without requeueing.
type permanentError struct {
	err error
}

func (e *permanentError) Error() string { return e.err.Error() }

func (e *permanentError) Unwrap() error { return e.err }

func permanent(err error) error { return &permanentError{err: err} }

// SetupWithManager registers the reconciler for finished review PipelineRuns.
func (r *PipelineRunReconciler) SetupWithManager(mgr ctrl.Manager) error {
	pred := predicate.NewPredicateFuncs(func(obj ctrlClient.Object) bool {
		pipelineRun, ok := obj.(*tektonpipelineApi.PipelineRun)
		if !ok {
			return false
		}

		return isReportable(pipelineRun)
	})

	return ctrl.NewControllerManagedBy(mgr).
		For(&tektonpipelineApi.PipelineRun{}, builder.WithPredicates(pred)).
		Complete(r)
}

// isReportable tells whether the PipelineRun is a finished review run that has
// not been reported yet.
func isReportable(pipelineRun *tektonpipelineApi.PipelineRun) bool {
	if pipelineRun.Labels[reporter.PipelineTypeLabel] != reporter.PipelineTypeReview {
		return false
	}

	if !pipelineRun.IsDone() {
		return false
	}

	_, reported := pipelineRun.Annotations[reporter.ReportedAnnotation]

	return !reported
}

// Reconcile publishes the PipelineRun result to its pull request exactly once.
func (r *PipelineRunReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Cheap gate on the cached copy first; the uncached confirmation below is
	// only paid for runs that still look reportable.
	pipelineRun := &tektonpipelineApi.PipelineRun{}

	ok, err := getReportable(ctx, r.client, req.NamespacedName, pipelineRun)
	if err != nil || !ok {
		return ctrl.Result{}, err
	}

	// The informer cache can lag behind this controller's own reported-annotation
	// patch; a stale copy here would publish the report a second time. The live
	// read is authoritative.
	ok, err = getReportable(ctx, r.reader, req.NamespacedName, pipelineRun)
	if err != nil || !ok {
		return ctrl.Result{}, err
	}

	// A cancelled run carries no review signal: the trigger auto-cancels runs
	// superseded by a newer commit, and the replacement run posts its own report.
	if isCancelled(pipelineRun) {
		logger.Info("Skipping report for cancelled PipelineRun")

		return ctrl.Result{}, r.markHandled(ctx, pipelineRun, reportSkipped)
	}

	// The strategy "new" never replaces the comment of another run.
	if r.config.CommentStrategy != reporter.CommentStrategyNew {
		superseded, err := r.hasNewerFinishedRun(ctx, pipelineRun)
		if err != nil {
			return ctrl.Result{}, err
		}

		if superseded {
			logger.Info("Skipping report: a newer review PipelineRun of the pull request has finished")

			return ctrl.Result{}, r.markHandled(ctx, pipelineRun, reportSkipped)
		}
	}

	if err := r.report(ctx, pipelineRun); err != nil {
		permErr := &permanentError{}
		if errors.As(err, &permErr) {
			logger.Info("Skipping PipelineRun report: a retry cannot publish it", "reason", err.Error())

			// Mark it handled so an unsupported/misconfigured run (e.g. a Gerrit
			// review, which has no provider yet) is not re-reconciled and
			// re-logged on every informer resync.
			return ctrl.Result{}, r.markHandled(ctx, pipelineRun, reportSkipped)
		}

		return ctrl.Result{}, err
	}

	if err := r.markHandled(ctx, pipelineRun, reportPublished); err != nil {
		return ctrl.Result{}, err
	}

	logger.Info("Published PipelineRun report to the pull request")

	return ctrl.Result{}, nil
}

// hasNewerFinishedRun reads the cache: a run that has a published report is already in it.
// A cancelled run does not count, because it gets no report.
func (r *PipelineRunReconciler) hasNewerFinishedRun(
	ctx context.Context,
	pipelineRun *tektonpipelineApi.PipelineRun,
) (bool, error) {
	codebaseName := pipelineRun.Labels[codebaseApi.CodebaseLabel]
	changeNumber := pipelineRun.Labels[reporter.ChangeNumberLabel]

	if codebaseName == "" || changeNumber == "" {
		return false, nil
	}

	pipelineRuns := &tektonpipelineApi.PipelineRunList{}
	if err := r.client.List(
		ctx,
		pipelineRuns,
		ctrlClient.InNamespace(pipelineRun.Namespace),
		ctrlClient.MatchingLabels{
			reporter.PipelineTypeLabel: reporter.PipelineTypeReview,
			codebaseApi.CodebaseLabel:  codebaseName,
			reporter.ChangeNumberLabel: changeNumber,
		},
	); err != nil {
		return false, fmt.Errorf("failed to list review PipelineRuns of codebase %s change %s: %w",
			codebaseName, changeNumber, err)
	}

	for idx := range pipelineRuns.Items {
		other := &pipelineRuns.Items[idx]

		if other.CreationTimestamp.After(pipelineRun.CreationTimestamp.Time) && other.IsDone() && !isCancelled(other) {
			return true, nil
		}
	}

	return false, nil
}

func (r *PipelineRunReconciler) report(ctx context.Context, pipelineRun *tektonpipelineApi.PipelineRun) error {
	codebaseName := pipelineRun.Labels[codebaseApi.CodebaseLabel]
	if codebaseName == "" {
		return permanent(fmt.Errorf("PipelineRun has no %s label", codebaseApi.CodebaseLabel))
	}

	resolution, err := r.gitServers.ResolveCodebase(ctx, pipelineRun.Namespace, codebaseName)
	if err != nil {
		if k8sErrors.IsNotFound(err) {
			return permanent(err)
		}

		return err
	}

	gitInfo := resolution.GitServer

	pullRequest, err := pullRequestRef(pipelineRun)
	if err != nil {
		return permanent(err)
	}

	gitProvider, err := r.newProvider(gitInfo.Provider, gitInfo.APIURL, gitInfo.Token)
	if err != nil {
		return permanent(err)
	}

	fetchLogs := resolveLogsReporting(ctx, r.config, gitInfo, pipelineRun)
	collectOpts := collector.Options{FetchLogs: fetchLogs, TailLines: r.config.TailLines}

	report, err := r.collector.Collect(ctx, pipelineRun, collectOpts)
	if err != nil {
		return err
	}

	masker := secretmask.NewMasker([]string{gitInfo.Token})

	for taskIdx := range report.Tasks {
		for stepIdx := range report.Tasks[taskIdx].Steps {
			step := &report.Tasks[taskIdx].Steps[stepIdx]
			step.LogTail = masker.Mask(step.LogTail)
		}
	}

	marker := fmt.Sprintf("<!-- krci-pipeline-report codebase=%s -->", codebaseName)

	collapsible := false
	if c, ok := gitProvider.(types.CollapsibleSectionsSupport); ok {
		collapsible = c.SupportsCollapsibleSections()
	}

	body := formatter.Truncate(
		r.formatter.Format(report, marker, formatter.Options{
			TailLines:           r.config.TailLines,
			CollapsibleSections: collapsible,
		}),
		reporter.MaxCommentBytes,
	)

	publishCtx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()

	if err := gitProvider.UpsertComment(publishCtx, pullRequest, types.Comment{
		Marker:   marker,
		Body:     body,
		Strategy: r.config.CommentStrategy,
	}); err != nil {
		// A CleanupError means the report itself was published and only the
		// recreate strategy's stale-comment sweep failed. Requeueing would
		// publish a duplicate report, so treat the run as reported; the next
		// recreate pass deletes the leftovers.
		cleanupErr := &types.CleanupError{}
		if errors.As(err, &cleanupErr) {
			log.FromContext(ctx).Error(err, "Failed to clean up stale report comments")

			return nil
		}

		if errors.Is(err, types.ErrCommentListLimit) {
			err = permanent(err)
		}

		return fmt.Errorf("failed to publish report comment: %w", err)
	}

	return nil
}

// getReportable treats a missing run as nothing-to-report, not an error.
func getReportable(
	ctx context.Context,
	reader ctrlClient.Reader,
	key k8sTypes.NamespacedName,
	pipelineRun *tektonpipelineApi.PipelineRun,
) (bool, error) {
	if err := reader.Get(ctx, key, pipelineRun); err != nil {
		if k8sErrors.IsNotFound(err) {
			return false, nil
		}

		return false, fmt.Errorf("failed to get PipelineRun: %w", err)
	}

	return isReportable(pipelineRun), nil
}

// isCancelled checks both the cancel request (spec.status) and the processed
// result (condition reason): depending on how far Tekton got with the cancel,
// either can be present without the other.
func isCancelled(pipelineRun *tektonpipelineApi.PipelineRun) bool {
	if pipelineRun.IsCancelled() || pipelineRun.IsGracefullyCancelled() || pipelineRun.IsGracefullyStopped() {
		return true
	}

	condition := pipelineRun.Status.GetCondition(apis.ConditionSucceeded)

	return condition != nil && condition.Reason == tektonpipelineApi.PipelineRunReasonCancelled.String()
}

// Report outcomes recorded in the reported annotation. isReportable only checks
// for the annotation's presence, so the value is informational.
const (
	reportPublished = "true"
	reportSkipped   = "skipped"
)

const fieldManager = "edp-tekton-reporter"

func (r *PipelineRunReconciler) markHandled(
	ctx context.Context,
	pipelineRun *tektonpipelineApi.PipelineRun,
	outcome string,
) error {
	// Server-side apply scoped to the single annotation the reporter owns:
	// tekton-chains and tekton-results apply their own annotation sets at the
	// same moment the run finishes, and disjoint field ownership never conflicts.
	patch := map[string]any{
		"apiVersion": tektonpipelineApi.SchemeGroupVersion.String(),
		"kind":       "PipelineRun",
		"metadata": map[string]any{
			"name":      pipelineRun.Name,
			"namespace": pipelineRun.Namespace,
			"annotations": map[string]string{
				reporter.ReportedAnnotation: outcome,
			},
		},
	}

	data, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("failed to marshal the reported-annotation patch: %w", err)
	}

	err = r.client.Patch(ctx, pipelineRun, ctrlClient.RawPatch(k8sTypes.ApplyPatchType, data),
		ctrlClient.FieldOwner(fieldManager), ctrlClient.ForceOwnership)
	if err != nil {
		return fmt.Errorf("failed to mark PipelineRun as reported: %w", err)
	}

	return nil
}

// resolveLogsReporting decides whether failed-step log tails are fetched for
// this PipelineRun. The global config flag is a hard ceiling: when it is off,
// the reporter has no pods/log RBAC, so annotations are never consulted. When
// it is on, a PipelineRun override wins over a GitServer override, which wins
// over the global default (enabled).
func resolveLogsReporting(
	ctx context.Context,
	cfg *reporter.Config,
	gitInfo *gitserver.Info,
	pipelineRun *tektonpipelineApi.PipelineRun,
) bool {
	if !cfg.LogsEnabled {
		return false
	}

	if v := logsOverride(ctx, pipelineRun.Annotations, "PipelineRun "+pipelineRun.Name); v != nil {
		return *v
	}

	if v := logsOverride(ctx, gitInfo.Annotations, "GitServer"); v != nil {
		return *v
	}

	return true
}

// logsOverride reads the logs-reporting override annotation from an object's
// annotations. A malformed value is logged and treated as absent, so a typo
// falls through the cascade instead of failing the report.
func logsOverride(ctx context.Context, annotations map[string]string, subject string) *bool {
	raw, ok := annotations[reporter.LogsReportingAnnotation]
	if !ok {
		return nil
	}

	value, err := strconv.ParseBool(raw)
	if err != nil {
		log.FromContext(ctx).Info(
			"Malformed logs-reporting annotation, falling through",
			"annotation", reporter.LogsReportingAnnotation,
			"value", raw,
			"subject", subject,
		)

		return nil
	}

	return &value
}

// pullRequestRef extracts the repository full name and pull request number
// from the PipelineRun metadata rendered by the review TriggerTemplates.
func pullRequestRef(pipelineRun *tektonpipelineApi.PipelineRun) (types.PullRequestRef, error) {
	resultAnnotations := map[string]string{}

	if raw := pipelineRun.Annotations[reporter.ResultAnnotationsKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &resultAnnotations); err != nil {
			return types.PullRequestRef{}, fmt.Errorf("failed to parse %s annotation: %w", reporter.ResultAnnotationsKey, err)
		}
	}

	repo := resultAnnotations[reporter.GitRepositoryAnnotation]
	if repo == "" {
		return types.PullRequestRef{},
			fmt.Errorf("PipelineRun metadata has no repository name (%s)", reporter.GitRepositoryAnnotation)
	}

	changeNumber := resultAnnotations[reporter.GitChangeNumberAnnotation]
	if changeNumber == "" {
		changeNumber = pipelineRun.Labels[reporter.ChangeNumberLabel]
	}

	number, err := strconv.Atoi(changeNumber)
	if err != nil || number <= 0 {
		return types.PullRequestRef{}, fmt.Errorf("invalid pull request number %q", changeNumber)
	}

	return types.PullRequestRef{RepoFullName: repo, Number: number}, nil
}
