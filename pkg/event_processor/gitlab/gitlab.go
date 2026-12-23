package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"go.uber.org/zap"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/epam/edp-tekton/pkg/event_processor"
	"github.com/epam/edp-tekton/pkg/gitserver"
)

type EventProcessor struct {
	resolver *gitserver.Resolver
}

func NewEventProcessor(ksClient ctrlClient.Reader, logger *zap.SugaredLogger) *EventProcessor {
	return &EventProcessor{
		resolver: gitserver.NewResolver(ksClient, logger),
	}
}

func (p *EventProcessor) Process(
	ctx context.Context,
	header http.Header,
	body []byte,
	ns, eventType string,
) (*event_processor.EventInfo, error) {
	webhook := gitserver.Webhook{Provider: event_processor.GitProviderGitLab, Header: header, Body: body}

	switch eventType {
	case event_processor.GitLabEventTypeCommentAdded:
		return p.processCommentEvent(ctx, webhook, ns)
	default:
		return p.processMergeEvent(ctx, webhook, ns)
	}
}

func (p *EventProcessor) processMergeEvent(
	ctx context.Context,
	webhook gitserver.Webhook,
	ns string,
) (*event_processor.EventInfo, error) {
	gitLabEvent := &event_processor.GitLabMergeRequestsEvent{}
	if err := json.Unmarshal(webhook.Body, gitLabEvent); err != nil {
		return nil, fmt.Errorf("failed to unmarshal GitLab event: %w", err)
	}

	if gitLabEvent.Project.PathWithNamespace == "" {
		return nil, errors.New("gitlab repository path empty")
	}

	if gitLabEvent.ObjectAttributes.TargetBranch == "" {
		return nil, errors.New("gitlab target branch empty")
	}

	repoPath := event_processor.ConvertRepositoryPath(gitLabEvent.Project.PathWithNamespace)

	resolution, err := p.resolver.ResolveRepository(ctx, ns, repoPath, webhook)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve repository: %w", err)
	}

	// Use merge_commit_sha if available (regular merge), otherwise use last_commit.id (fast-forward merge)
	headSha := gitLabEvent.ObjectAttributes.MergeCommitSha
	if headSha == "" {
		headSha = gitLabEvent.ObjectAttributes.LastCommit.ID
	}

	return &event_processor.EventInfo{
		GitProvider:  event_processor.GitProviderGitLab,
		RepoPath:     repoPath,
		TargetBranch: gitLabEvent.ObjectAttributes.TargetBranch,
		Type:         event_processor.EventTypeMerge,
		Codebase:     resolution.Codebase,
		GitServer:    resolution.GitServer,
		PullRequest: &event_processor.PullRequest{
			HeadSha:           headSha,
			Title:             gitLabEvent.ObjectAttributes.Title,
			HeadRef:           gitLabEvent.ObjectAttributes.SourceBranch,
			ChangeNumber:      gitLabEvent.ObjectAttributes.ChangeNumber,
			LastCommitMessage: gitLabEvent.ObjectAttributes.LastCommit.Message,
			Author:            gitLabEvent.User.Username,
			AuthorAvatarUrl:   gitLabEvent.User.AvatarUrl,
			Url:               gitLabEvent.ObjectAttributes.Url,
		},
	}, nil
}

func (p *EventProcessor) processCommentEvent(
	ctx context.Context,
	webhook gitserver.Webhook,
	ns string,
) (*event_processor.EventInfo, error) {
	gitLabEvent := &event_processor.GitLabCommentEvent{}
	if err := json.Unmarshal(webhook.Body, gitLabEvent); err != nil {
		return nil, fmt.Errorf("failed to unmarshal GitLab event: %w", err)
	}

	if gitLabEvent.Project.PathWithNamespace == "" {
		return nil, errors.New("gitlab repository path empty")
	}

	repoPath := event_processor.ConvertRepositoryPath(gitLabEvent.Project.PathWithNamespace)

	resolution, err := p.resolver.ResolveRepository(ctx, ns, repoPath, webhook)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve repository: %w", err)
	}

	// TargetBranch is empty for a note that is not on a merge request.
	if gitLabEvent.MergeRequest.TargetBranch == "" {
		return &event_processor.EventInfo{
			GitProvider: event_processor.GitProviderGitLab,
			RepoPath:    repoPath,
			Type:        event_processor.EventTypeReviewComment,
		}, nil
	}

	return &event_processor.EventInfo{
		GitProvider:        event_processor.GitProviderGitLab,
		RepoPath:           repoPath,
		TargetBranch:       gitLabEvent.MergeRequest.TargetBranch,
		Type:               event_processor.EventTypeReviewComment,
		Codebase:           resolution.Codebase,
		GitServer:          resolution.GitServer,
		HasPipelineRecheck: event_processor.ContainsPipelineRecheckPrefix(gitLabEvent.ObjectAttributes.Note),
		PullRequest: &event_processor.PullRequest{
			HeadSha:           gitLabEvent.MergeRequest.LastCommit.ID,
			Title:             gitLabEvent.MergeRequest.Title,
			HeadRef:           gitLabEvent.MergeRequest.SourceBranch,
			ChangeNumber:      gitLabEvent.MergeRequest.ChangeNumber,
			LastCommitMessage: gitLabEvent.MergeRequest.LastCommit.Message,
			Author:            gitLabEvent.User.Username,
			AuthorAvatarUrl:   gitLabEvent.User.AvatarUrl,
			Url:               gitLabEvent.MergeRequest.Url,
		},
	}, nil
}
