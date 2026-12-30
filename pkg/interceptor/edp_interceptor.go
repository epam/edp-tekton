package interceptor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	triggersv1 "github.com/tektoncd/triggers/pkg/apis/triggers/v1beta1"
	"github.com/tektoncd/triggers/pkg/interceptors"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc/codes"
	"k8s.io/utils/ptr"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor"
	"github.com/epam/edp-tekton/pkg/gitserver"
	"github.com/epam/edp-tekton/pkg/gitserver/signature"
	"github.com/epam/edp-tekton/pkg/reporter/provider"
)

const (
	timeoutEnv = "INTERCEPTOR_TIMEOUT"
	// DefaultTimeout is less than the time that an EventListener waits for the answer: 10 s, the default of
	// -el-httpclient-responseheadertimeout in the Tekton Triggers controller.
	DefaultTimeout = 8 * time.Second
	minTimeout     = 3 * time.Second
	// MaxTimeout is less than the write timeout of the HTTP server.
	MaxTimeout = 15 * time.Second
)

// Redacted in the request log. Canonical form.
var credentialHeaders = append(signature.HeaderNames(), "Authorization")

// EDPInterceptorInterface is an interface for EDPInterceptor.
type EDPInterceptorInterface interface {
	Execute(r *http.Request) ([]byte, error)
}

// EDPInterceptor is an interceptor for EDP.
type EDPInterceptor struct {
	gitHubProcessor     event_processor.Processor
	gitLabProcessor     event_processor.Processor
	gerritProcessor     event_processor.Processor
	bitbucketProcessor  event_processor.Processor
	client              ctrlClient.Client
	logger              *zap.SugaredLogger
	statusSetterFactory commitStatusSetterFactory
	portalBaseURL       string
	deduper             *reviewDeduper
	defaultSA           string
	timeout             time.Duration
}

// NewEDPInterceptor creates a new EDPInterceptor.
func NewEDPInterceptor(
	c ctrlClient.Client,
	gitHubProcessor event_processor.Processor,
	gitLabProcessor event_processor.Processor,
	gerritProcessor event_processor.Processor,
	bitbucketProcessor event_processor.Processor,
	l *zap.SugaredLogger,
) *EDPInterceptor {
	return &EDPInterceptor{
		gitHubProcessor:     gitHubProcessor,
		gitLabProcessor:     gitLabProcessor,
		gerritProcessor:     gerritProcessor,
		bitbucketProcessor:  bitbucketProcessor,
		client:              c,
		logger:              l,
		statusSetterFactory: provider.NewCommitStatusSetter,
		portalBaseURL:       os.Getenv(portalBaseURLEnv),
		deduper:             newReviewDeduper(),
		defaultSA:           newDefaultServiceAccount(),
		timeout:             newTimeout(l),
	}
}

func newTimeout(log *zap.SugaredLogger) time.Duration {
	value := os.Getenv(timeoutEnv)
	if value == "" {
		return DefaultTimeout
	}

	timeout, err := time.ParseDuration(value)
	if err != nil {
		log.Errorf("%s is not a duration, using %s: %s", timeoutEnv, DefaultTimeout, err)

		return DefaultTimeout
	}

	permitted := min(max(timeout, minTimeout), MaxTimeout)
	if permitted != timeout {
		log.Errorf("%s %s is not between %s and %s, using %s", timeoutEnv, timeout, minTimeout, MaxTimeout, permitted)
	}

	return permitted
}

// Execute executes the interceptor.
func (i *EDPInterceptor) Execute(r *http.Request) ([]byte, error) {
	ctx, cancel := context.WithTimeout(r.Context(), i.timeout)
	defer cancel()

	var body bytes.Buffer

	defer func() {
		if err := r.Body.Close(); err != nil {
			i.logger.Errorf("Failed to close body: %s", err)
		}
	}()

	if _, err := io.Copy(&body, r.Body); err != nil {
		return nil, internal(fmt.Errorf("failed to read body: %w", err))
	}

	var ireq triggersv1.InterceptorRequest
	if err := json.Unmarshal(body.Bytes(), &ireq); err != nil {
		return nil, badRequest(fmt.Errorf("failed to parse body as InterceptorRequest: %w", err))
	}

	if ireq.Context == nil {
		return nil, badRequest(errors.New("InterceptorRequest has no context"))
	}

	log := i.requestLogger(&ireq)
	logRequest(log, &ireq)

	iresp := i.Process(ctx, &ireq)

	respBytes, err := json.Marshal(iresp)
	if err != nil {
		return nil, internal(err)
	}

	log.Debugf("Interceptor response is: %s", respBytes)

	return respBytes, nil
}

func logRequest(log *zap.SugaredLogger, r *triggersv1.InterceptorRequest) {
	if !log.Level().Enabled(zapcore.DebugLevel) {
		return
	}

	redacted := *r
	redacted.Header = make(map[string][]string, len(r.Header))

	for name, values := range r.Header {
		if slices.Contains(credentialHeaders, http.CanonicalHeaderKey(name)) {
			values = []string{"[REDACTED]"}
		}

		redacted.Header[name] = values
	}

	b, err := json.Marshal(&redacted)
	if err != nil {
		log.Errorf("Failed to marshal the interceptor request for the log: %s", err)

		return
	}

	log.Debugf("Interceptor request is: %s", b)
}

// requestLogger returns a logger scoped to the webhook event, so every log
// line of one request can be correlated across concurrent deliveries: the
// EventListener logs the same eventID and stamps it on the PipelineRuns it
// creates as the triggers.tekton.dev/triggers-eventid label.
func (i *EDPInterceptor) requestLogger(r *triggersv1.InterceptorRequest) *zap.SugaredLogger {
	return i.logger.With("eventID", r.Context.EventID, "trigger", r.Context.TriggerID)
}

// Process processes the interceptor request. r.Context must not be nil.
func (i *EDPInterceptor) Process(
	ctx context.Context,
	r *triggersv1.InterceptorRequest,
) *triggersv1.InterceptorResponse {
	log := i.requestLogger(r)

	event, err := i.processEvent(ctx, r)
	if err != nil {
		return fail(log, codes.InvalidArgument, err)
	}

	log = log.With("repo", event.RepoPath, "branch", event.TargetBranch, "type", event.Type)

	log.Infof("Processing webhook event: repo %s, target branch %s, type %s",
		event.RepoPath, event.TargetBranch, event.Type)

	if event.IsReviewCommentEvent() {
		if !event.HasPipelineRecheck {
			log.Infof("Pipeline recheck comment is not found, skipping pipeline triggering")

			return &triggersv1.InterceptorResponse{
				Continue: false,
			}
		}

		log.Infof("Found comment for recheck, triggering pipeline")
	}

	ns, _ := triggersv1.ParseTriggerID(r.Context.TriggerID)

	if i.deduper.alreadyReviewed(ns, event) {
		log.Infof("Bitbucket update carries no new commits (head %s already triggered a review), skipping",
			event.PullRequest.HeadSha)

		return &triggersv1.InterceptorResponse{Continue: false}
	}

	prepareCodebase(event.Codebase)

	trigger := true

	codebaseBranch, err := i.getCodebaseBranch(ctx, event.Codebase.Name, event.TargetBranch, ns)
	if err != nil {
		if !errors.Is(err, ErrCodebasesBranchNotFound) {
			return fail(log, codes.Internal, err)
		}

		trigger = false

		log.Infof("CodebaseBranch with the git branch %s not found, skipping pipeline triggering. "+
			"You can ignore this message otherwise add branch %s to codebase %s for the pipeline triggering",
			event.TargetBranch,
			event.TargetBranch,
			event.Codebase.Name,
		)
	}

	// A read that can refuse the event must precede the deduper record, which skips a later
	// Bitbucket update with the same head, and the best-effort steps, which cancel older runs
	// and can use up the time of the request.
	serviceAccounts, err := i.resolveServiceAccounts(
		ctx, log, ns, codebaseBranch, triggeredPipelineTypes(r.InterceptorParams))
	if err != nil {
		return fail(log, codes.Internal, err)
	}

	if trigger {
		i.deduper.record(ns, event)
	}

	if trigger && cancelInProgressEnabled(r.InterceptorParams) &&
		event.PullRequest != nil && event.PullRequest.ChangeNumber > 0 {
		// Cancellation is best-effort: a failure must not block triggering the new PipelineRun.
		if err := i.cancelInProgressPipelineRuns(ctx, log, ns, event); err != nil {
			log.Errorf("Failed to cancel in-progress PipelineRuns: %s", err)
		}
	}

	if trigger && queuedStatusReportingEnabled(r.InterceptorParams) &&
		event.PullRequest != nil && event.PullRequest.HeadSha != "" {
		// Status posting is best-effort: a failure must not block triggering the
		// new PipelineRun. It runs synchronously on purpose: the PipelineRun must
		// not exist before the QUEUED status is posted, otherwise a fast-starting
		// run's own status post could race a detached QUEUED post — GitHub and
		// Bitbucket have no status state machine, so a late QUEUED would overwrite
		// the newer state. postQueuedCommitStatus bounds itself with its own
		// timeout so the webhook budget is preserved.
		if err := i.postQueuedCommitStatus(ctx, log, event); err != nil {
			log.Errorf("Failed to post queued commit status: %s", err)
		}
	}

	return &triggersv1.InterceptorResponse{
		Continue: trigger,
		Extensions: map[string]any{
			"spec":            event.Codebase.Spec,
			"codebase":        event.Codebase.Name,
			"targetBranch":    event.TargetBranch,
			"pullRequest":     event.PullRequest,
			"codebasebranch":  getCodebaseBranchNameOrEmpty(codebaseBranch),
			"pipelines":       getCodeBaseBranchPipelinesOrEmpty(codebaseBranch),
			"serviceAccounts": serviceAccounts,
			"gitServer":       gitServerExtension(event.GitServer),
		},
	}
}

// fail logs err and returns a response that stops trigger processing.
// The EventListener logs interceptor failures at debug level only.
func fail(log *zap.SugaredLogger, code codes.Code, err error) *triggersv1.InterceptorResponse {
	log.Errorw("Failed to process webhook event", "error", err)

	return interceptors.Fail(code, err.Error())
}

// processEvent returns event info from interceptor request.
func (i *EDPInterceptor) processEvent(
	ctx context.Context,
	r *triggersv1.InterceptorRequest,
) (*event_processor.EventInfo, error) {
	githubEventType, isGitHubEvent := r.Header["X-Github-Event"]
	gitLabEventType, isGitLabEvent := r.Header["X-Gitlab-Event"]
	bitbucketEventType, isBitbucketEvent := r.Header["X-Event-Key"]
	ns, _ := triggersv1.ParseTriggerID(r.Context.TriggerID)
	header := http.Header(r.Header)
	body := []byte(r.Body)

	// The Trigger filters on the header of its own provider: the processor must be of the same provider.
	if (isGitHubEvent && isGitLabEvent) || (isGitHubEvent && isBitbucketEvent) || (isGitLabEvent && isBitbucketEvent) {
		return nil, errors.New("webhook has event headers of more than one git provider")
	}

	if isGitLabEvent {
		event, err := i.gitLabProcessor.Process(ctx, header, body, ns, getEventTypeFromHeader(gitLabEventType))
		if err != nil {
			return nil, fmt.Errorf("failed to process GitLab event: %w", err)
		}

		return event, nil
	}

	if isGitHubEvent {
		event, err := i.gitHubProcessor.Process(ctx, header, body, ns, getEventTypeFromHeader(githubEventType))
		if err != nil {
			return nil, fmt.Errorf("failed to process GitHub event: %w", err)
		}

		return event, nil
	}

	if isBitbucketEvent {
		event, err := i.bitbucketProcessor.Process(ctx, header, body, ns, getEventTypeFromHeader(bitbucketEventType))
		if err != nil {
			return nil, fmt.Errorf("failed to process Bitbucket event: %w", err)
		}

		return event, nil
	}

	event, err := i.gerritProcessor.Process(ctx, header, body, ns, "")
	if err != nil {
		return nil, fmt.Errorf("failed to process Gerrit event: %w", err)
	}

	return event, nil
}

func (i *EDPInterceptor) getCodebaseBranch(
	ctx context.Context,
	codebaseName, gitBranch, namespace string,
) (*codebaseApi.CodebaseBranch, error) {
	codebaseBranchList := &codebaseApi.CodebaseBranchList{}
	if err := i.client.List(
		ctx,
		codebaseBranchList,
		ctrlClient.MatchingLabels{
			codebaseApi.CodebaseLabel: codebaseName,
		},
		ctrlClient.InNamespace(namespace),
	); err != nil {
		return nil, fmt.Errorf("failed to get CodebaseBranch for codebase %s and branch %s: %w", codebaseName, gitBranch, err)
	}

	for _, codebaseBranch := range codebaseBranchList.Items {
		if codebaseBranch.Spec.BranchName == gitBranch {
			return &codebaseBranch, nil
		}
	}

	return nil, fmt.Errorf("%w for codebase %s and branch %s", ErrCodebasesBranchNotFound, codebaseName, gitBranch)
}

// getEventTypeFromHeader returns event type from header.
func getEventTypeFromHeader(headerData []string) string {
	if len(headerData) == 0 {
		return ""
	}

	return headerData[0]
}

// prepareCodebase prepares codebase for interceptor response.
func prepareCodebase(codebase *codebaseApi.Codebase) {
	codebase.Spec.Framework = strings.ToLower(codebase.Spec.Framework)
	codebase.Spec.BuildTool = strings.ToLower(codebase.Spec.BuildTool)

	// TriggerBindings read $(extensions.spec.commitMessagePattern); normalize nil so the JSONPath resolves.
	if codebase.Spec.CommitMessagePattern == nil {
		codebase.Spec.CommitMessagePattern = ptr.To("")
	}
}

// A nil info gives empty values: the TriggerBinding JSONPaths must resolve.
func gitServerExtension(info *gitserver.Info) map[string]string {
	if info == nil {
		info = &gitserver.Info{}
	}

	return map[string]string{
		"name":       info.Name,
		"secretName": info.SecretName,
		"cloneUrl":   info.CloneURL,
	}
}

func getCodebaseBranchNameOrEmpty(codebaseBranch *codebaseApi.CodebaseBranch) string {
	if codebaseBranch == nil {
		return ""
	}

	return codebaseBranch.Name
}
func getCodeBaseBranchPipelinesOrEmpty(codebaseBranch *codebaseApi.CodebaseBranch) map[string]string {
	if codebaseBranch == nil {
		return nil
	}

	return codebaseBranch.Spec.Pipelines
}
