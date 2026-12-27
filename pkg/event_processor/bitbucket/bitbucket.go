package bitbucket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-resty/resty/v2"
	"go.uber.org/zap"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/epam/edp-tekton/pkg/event_processor"
	"github.com/epam/edp-tekton/pkg/gitserver"
	"github.com/epam/edp-tekton/pkg/redirect"
)

type EventProcessor struct {
	resolver    *gitserver.Resolver
	restyClient *resty.Client
}

type EventProcessorOptions struct {
	Logger      *zap.SugaredLogger
	RestyClient *resty.Client
}

func NewEventProcessor(ksClient ctrlClient.Reader, options *EventProcessorOptions) *EventProcessor {
	if options == nil {
		options = &EventProcessorOptions{}
	}

	if options.Logger == nil {
		options.Logger = zap.NewNop().Sugar()
	}

	if options.RestyClient == nil {
		options.RestyClient = resty.New().
			SetTransport(&redirect.Guard{}).
			SetBaseURL("https://api.bitbucket.org/2.0")
	}

	return &EventProcessor{
		resolver:    gitserver.NewResolver(ksClient, options.Logger),
		restyClient: options.RestyClient,
	}
}

func (p *EventProcessor) Process(
	ctx context.Context,
	header http.Header,
	body []byte,
	ns, eventType string,
) (*event_processor.EventInfo, error) {
	bitbucketEvent := &event_processor.BitbucketEvent{}
	if err := json.Unmarshal(body, bitbucketEvent); err != nil {
		return nil, fmt.Errorf("failed to unmarshal Bitbucket event: %w", err)
	}

	if bitbucketEvent.Repository.FullName == "" {
		return nil, errors.New("bitbucket repository path empty")
	}

	if bitbucketEvent.PullRequest.Destination.Branch.Name == "" {
		return nil, errors.New("bitbucket target branch empty")
	}

	repoPath := event_processor.ConvertRepositoryPath(bitbucketEvent.Repository.FullName)

	resolution, err := p.resolver.ResolveRepository(ctx, ns, repoPath, gitserver.Webhook{
		Provider: event_processor.GitProviderBitbucket,
		Header:   header,
		Body:     body,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to resolve repository: %w", err)
	}

	commitMessage, err := p.getPRLatestCommitMessage(
		ctx,
		resolution.GitServer.Token,
		bitbucketEvent.Repository.FullName,
		bitbucketEvent.PullRequest.ID,
	)
	if err != nil {
		return nil, err
	}

	eventInfo := &event_processor.EventInfo{
		GitProvider:  event_processor.GitProviderBitbucket,
		RepoPath:     repoPath,
		TargetBranch: bitbucketEvent.PullRequest.Destination.Branch.Name,
		Type:         event_processor.EventTypeMerge,
		Codebase:     resolution.Codebase,
		GitServer:    resolution.GitServer,
		PullRequest: &event_processor.PullRequest{
			HeadSha:           bitbucketEvent.PullRequest.Source.Commit.Hash,
			Title:             bitbucketEvent.PullRequest.Title,
			HeadRef:           bitbucketEvent.PullRequest.Source.Branch.Name,
			ChangeNumber:      bitbucketEvent.PullRequest.ID,
			LastCommitMessage: commitMessage,
			Author:            bitbucketEvent.PullRequest.Author.DisplayName,
			AuthorAvatarUrl:   bitbucketEvent.PullRequest.Author.Links.Avatar.Href,
			Url:               bitbucketEvent.PullRequest.Links.Html.Href,
		},
	}

	switch eventType {
	case event_processor.BitbucketEventTypeCommentAdded:
		eventInfo.Type = event_processor.EventTypeReviewComment
		eventInfo.HasPipelineRecheck = event_processor.ContainsPipelineRecheckPrefix(bitbucketEvent.Comment.Content.Raw)
	case event_processor.BitbucketEventTypePullRequestUpdated:
		eventInfo.Type = event_processor.EventTypePullRequestUpdate
	}

	return eventInfo, nil
}

type getPRCommitsResp struct {
	Values []struct {
		Message string `json:"message"`
	} `json:"values"`
}

func (p *EventProcessor) getPRLatestCommitMessage(
	ctx context.Context,
	gitServerToken string,
	repoFullName string,
	prID int,
) (string, error) {
	commits := getPRCommitsResp{}

	r, err := p.restyClient.R().
		SetContext(ctx).
		ForceContentType("application/json").
		SetHeader("Authorization", fmt.Sprintf("Bearer %s", gitServerToken)).
		SetResult(&commits).
		Get(fmt.Sprintf("/repositories/%s/pullrequests/%d/commits?fields=values.message&pagelen=1", repoFullName, prID))
	if err != nil {
		return "", fmt.Errorf("failed to get PR latest commit message: %w", err)
	}

	if r.IsError() {
		return "", fmt.Errorf("failed to get PR latest commit message: status %s",
			strings.TrimSpace(r.Status()+" "+r.String()))
	}

	if len(commits.Values) == 0 {
		return "", errors.New("pull request doesn't have commits")
	}

	return commits.Values[0].Message, nil
}
