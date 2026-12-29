package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/go-github/v81/github"
	"go.uber.org/zap"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/epam/edp-tekton/pkg/event_processor"
	"github.com/epam/edp-tekton/pkg/gitserver"
	"github.com/epam/edp-tekton/pkg/gitserver/githubapi"
)

type EventProcessor struct {
	resolver     *gitserver.Resolver
	gitHubClient func(apiURL, token string) (*github.Client, error)
}

type EventProcessorOptions struct {
	Logger *zap.SugaredLogger
	// Default: githubapi.NewClient.
	GitHubClient func(apiURL, token string) (*github.Client, error)
}

func NewEventProcessor(
	ksClient ctrlClient.Reader,
	options *EventProcessorOptions,
) *EventProcessor {
	if options == nil {
		options = &EventProcessorOptions{}
	}

	if options.Logger == nil {
		options.Logger = zap.NewNop().Sugar()
	}

	if options.GitHubClient == nil {
		options.GitHubClient = githubapi.NewClient
	}

	return &EventProcessor{
		resolver:     gitserver.NewResolver(ksClient, options.Logger),
		gitHubClient: options.GitHubClient,
	}
}

func (p *EventProcessor) Process(
	ctx context.Context,
	header http.Header,
	body []byte,
	ns, eventType string,
) (*event_processor.EventInfo, error) {
	webhook := gitserver.Webhook{Provider: event_processor.GitProviderGitHub, Header: header, Body: body}

	switch eventType {
	case event_processor.GitHubEventTypeCommentAdded:
		return p.processCommentEvent(ctx, webhook, ns)
	default:
		return p.processMergeEvent(ctx, webhook, ns)
	}
}

// processMergeEvent processes GitHub pull request event.
func (p *EventProcessor) processMergeEvent(
	ctx context.Context,
	webhook gitserver.Webhook,
	ns string,
) (*event_processor.EventInfo, error) {
	gitHubEvent := &github.PullRequestEvent{}
	if err := json.Unmarshal(webhook.Body, gitHubEvent); err != nil {
		return nil, fmt.Errorf("failed to unmarshal GitHub event: %w", err)
	}

	if gitHubEvent.Repo == nil || gitHubEvent.Repo.FullName == nil || *gitHubEvent.Repo.FullName == "" {
		return nil, errors.New("github repository path empty")
	}

	if gitHubEvent.PullRequest == nil ||
		gitHubEvent.PullRequest.Base == nil ||
		gitHubEvent.PullRequest.Base.Ref == nil ||
		*gitHubEvent.PullRequest.Base.Ref == "" {
		return nil, errors.New("github target branch empty")
	}

	if gitHubEvent.GetPullRequest().GetHead() == nil {
		return nil, errors.New("github head branch empty")
	}

	repoPath := event_processor.ConvertRepositoryPath(*gitHubEvent.Repo.FullName)

	resolution, err := p.resolver.ResolveRepository(ctx, ns, repoPath, webhook)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve repository %s for GitHub PullRequestEvent: %w", repoPath, err)
	}

	client, err := p.gitHubClient(resolution.GitServer.APIURL, resolution.GitServer.Token)
	if err != nil {
		return nil, fmt.Errorf("failed to create GitHub client: %w", err)
	}

	commitMessage, err := p.getCommitMessage(
		ctx,
		client,
		gitHubEvent.GetRepo().GetOwner().GetLogin(),
		gitHubEvent.GetRepo().GetName(),
		gitHubEvent.GetNumber(),
	)
	if err != nil {
		return nil, err
	}

	return &event_processor.EventInfo{
		GitProvider:  event_processor.GitProviderGitHub,
		RepoPath:     repoPath,
		TargetBranch: *gitHubEvent.PullRequest.Base.Ref,
		Codebase:     resolution.Codebase,
		GitServer:    resolution.GitServer,
		Type:         event_processor.EventTypeMerge,
		PullRequest: &event_processor.PullRequest{
			HeadRef:           gitHubEvent.GetPullRequest().GetHead().GetRef(),
			HeadSha:           gitHubEvent.GetPullRequest().GetHead().GetSHA(),
			Title:             gitHubEvent.GetPullRequest().GetTitle(),
			ChangeNumber:      gitHubEvent.GetNumber(),
			LastCommitMessage: commitMessage,
			Author:            gitHubEvent.GetPullRequest().GetUser().GetLogin(),
			AuthorAvatarUrl:   gitHubEvent.GetPullRequest().GetUser().GetAvatarURL(),
			Url:               gitHubEvent.GetPullRequest().GetHTMLURL(),
		},
	}, nil
}

// processCommentEvent processes GitHub comment event.
// nolint:funlen // function is not so complex
func (p *EventProcessor) processCommentEvent(
	ctx context.Context,
	webhook gitserver.Webhook,
	ns string,
) (*event_processor.EventInfo, error) {
	event := &github.IssueCommentEvent{}
	if err := json.Unmarshal(webhook.Body, event); err != nil {
		return nil, fmt.Errorf("failed to unmarshal GitHub IssueCommentEvent: %w", err)
	}

	repoPath := event_processor.ConvertRepositoryPath(event.GetRepo().GetFullName())

	resolution, err := p.resolver.ResolveRepository(ctx, ns, repoPath, webhook)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve repository %s for GitHub IssueCommentEvent: %w", repoPath, err)
	}

	// GitHub sets issue.pull_request only for comments on a pull request.
	if event.GetAction() != "created" || event.GetIssue().GetPullRequestLinks() == nil {
		return &event_processor.EventInfo{
			GitProvider: event_processor.GitProviderGitHub,
			RepoPath:    repoPath,
			Type:        event_processor.EventTypeReviewComment,
		}, nil
	}

	client, err := p.gitHubClient(resolution.GitServer.APIURL, resolution.GitServer.Token)
	if err != nil {
		return nil, fmt.Errorf("failed to create GitHub client: %w", err)
	}

	pullReq, _, err := client.PullRequests.Get(
		ctx,
		event.GetRepo().GetOwner().GetLogin(),
		event.GetRepo().GetName(),
		event.GetIssue().GetNumber(),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get GitHub pull request: %w", err)
	}

	if pullReq.GetBase() == nil {
		return nil, errors.New("github target branch empty")
	}

	if pullReq.GetHead() == nil {
		return nil, errors.New("github head branch empty")
	}

	commitMessage, err := p.getCommitMessage(
		ctx,
		client,
		event.GetRepo().GetOwner().GetLogin(),
		event.GetRepo().GetName(),
		event.GetIssue().GetNumber(),
	)
	if err != nil {
		return nil, err
	}

	return &event_processor.EventInfo{
		GitProvider:        event_processor.GitProviderGitHub,
		RepoPath:           repoPath,
		TargetBranch:       pullReq.GetBase().GetRef(),
		Type:               event_processor.EventTypeReviewComment,
		HasPipelineRecheck: event_processor.ContainsPipelineRecheckPrefix(event.GetComment().GetBody()),
		Codebase:           resolution.Codebase,
		GitServer:          resolution.GitServer,
		PullRequest: &event_processor.PullRequest{
			HeadRef:           pullReq.GetHead().GetRef(),
			HeadSha:           pullReq.GetHead().GetSHA(),
			Title:             pullReq.GetTitle(),
			ChangeNumber:      pullReq.GetNumber(),
			LastCommitMessage: commitMessage,
			Author:            pullReq.GetUser().GetLogin(),
			AuthorAvatarUrl:   pullReq.GetUser().GetAvatarURL(),
			Url:               pullReq.GetHTMLURL(),
		},
	}, nil
}

func (*EventProcessor) getCommitMessage(
	ctx context.Context,
	client *github.Client,
	owner string,
	repo string,
	number int,
) (string, error) {
	commits, _, err := client.PullRequests.ListCommits(ctx, owner, repo, number, nil)
	if err != nil {
		return "", fmt.Errorf("failed to get GitHub pull request commits: %w", err)
	}

	if len(commits) == 0 {
		return "", errors.New("github pull request commits empty")
	}

	m := commits[len(commits)-1].Commit.Message

	if m == nil {
		return "", nil
	}

	return *m, nil
}
