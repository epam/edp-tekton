package gitlab

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"

	"github.com/epam/edp-tekton/pkg/event_processor"
	"github.com/epam/edp-tekton/pkg/gitserver"
)

const testWebhookSecret = "webhook-secret"

func signedWebhook(body []byte) gitserver.Webhook {
	return gitserver.Webhook{
		Provider: event_processor.GitProviderGitLab,
		Header:   http.Header{"X-Gitlab-Token": {testWebhookSecret}},
		Body:     body,
	}
}

// createTestCodebase creates a test codebase for GitLab testing.
func createTestCodebase() *codebaseApi.Codebase {
	return &codebaseApi.Codebase{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-codebase",
			Namespace: "default",
		},
		Spec: codebaseApi.CodebaseSpec{
			GitUrlPath: "/o/r",
			GitServer:  "gitlab",
		},
	}
}

func withGitServer(objects []client.Object) []client.Object {
	return append(
		objects,
		&codebaseApi.GitServer{
			ObjectMeta: metav1.ObjectMeta{Name: "gitlab", Namespace: "default"},
			Spec: codebaseApi.GitServerSpec{
				GitHost:          "gitlab.example.com",
				GitProvider:      codebaseApi.GitProviderGitlab,
				GitUser:          "git",
				SshPort:          22,
				NameSshKeySecret: "ci-gitlab",
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "ci-gitlab", Namespace: "default"},
			Data:       map[string][]byte{"token": []byte("gl-token"), "secretString": []byte(testWebhookSecret)},
		},
	)
}

func withWantGitServer(want *event_processor.EventInfo) *event_processor.EventInfo {
	if want == nil || want.Codebase == nil {
		return want
	}

	want.GitServer = &gitserver.Info{
		Name:       "gitlab",
		Provider:   codebaseApi.GitProviderGitlab,
		Host:       "gitlab.example.com",
		SecretName: "ci-gitlab",
		CloneURL:   "ssh://git@gitlab.example.com:22/o/r",
		Token:      "gl-token",
	}

	return want
}

// gitLabMergeTestArgs defines the args structure for GitLab merge tests.
type gitLabMergeTestArgs struct {
	body any
}

// createGitLabMergeTestCase creates a test case for GitLab merge event processing.
func createGitLabMergeTestCase(
	name string,
	mergeCommitSha string,
	lastCommitSha string,
) struct {
	name        string
	args        gitLabMergeTestArgs
	kubeObjects []client.Object
	wantErr     require.ErrorAssertionFunc
	want        *event_processor.EventInfo
} {
	headSha := mergeCommitSha
	if headSha == "" {
		headSha = lastCommitSha
	}

	return struct {
		name        string
		args        gitLabMergeTestArgs
		kubeObjects []client.Object
		wantErr     require.ErrorAssertionFunc
		want        *event_processor.EventInfo
	}{
		name: name,
		args: gitLabMergeTestArgs{
			body: event_processor.GitLabMergeRequestsEvent{
				Project: event_processor.GitLabProject{
					PathWithNamespace: "/o/r",
				},
				ObjectAttributes: event_processor.GitLabMergeRequest{
					TargetBranch:   "master",
					Title:          "fix",
					MergeCommitSha: mergeCommitSha,
					LastCommit: event_processor.GitLabCommit{
						ID:      lastCommitSha,
						Message: "commit message",
					},
					SourceBranch: "feature1",
					ChangeNumber: 1,
					Url:          "https://gitlab.example.com/o/r/-/merge_requests/1",
				},
				User: event_processor.GitLabUser{
					Username:  "gluser",
					AvatarUrl: "https://gitlab.com/avatar/gluser",
				},
			},
		},
		kubeObjects: []client.Object{createTestCodebase()},
		wantErr:     require.NoError,
		want: &event_processor.EventInfo{
			GitProvider:  event_processor.GitProviderGitLab,
			RepoPath:     "/o/r",
			TargetBranch: "master",
			Type:         event_processor.EventTypeMerge,
			Codebase: &codebaseApi.Codebase{
				ObjectMeta: metav1.ObjectMeta{
					Name:            "test-codebase",
					Namespace:       "default",
					ResourceVersion: "999",
				},
				Spec: codebaseApi.CodebaseSpec{
					GitUrlPath: "/o/r",
					GitServer:  "gitlab",
				},
			},
			PullRequest: &event_processor.PullRequest{
				HeadSha:           headSha,
				Title:             "fix",
				HeadRef:           "feature1",
				ChangeNumber:      1,
				LastCommitMessage: "commit message",
				Author:            "gluser",
				AuthorAvatarUrl:   "https://gitlab.com/avatar/gluser",
				Url:               "https://gitlab.example.com/o/r/-/merge_requests/1",
			},
		},
	}
}

func TestGitLabEventProcessor_processMergeEvent(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	require.NoError(t, codebaseApi.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	tests := []struct {
		name        string
		args        gitLabMergeTestArgs
		kubeObjects []client.Object
		wantErr     require.ErrorAssertionFunc
		want        *event_processor.EventInfo
	}{
		createGitLabMergeTestCase(
			"merge event with merge_commit_sha (regular merge)",
			"merge-commit-sha-456",
			"123",
		),
		createGitLabMergeTestCase(
			"merge event without merge_commit_sha (fast-forward merge)",
			"",
			"last-commit-sha-123",
		),
		{
			name: "failed to get codebase",
			args: gitLabMergeTestArgs{
				body: event_processor.GitLabMergeRequestsEvent{
					Project: event_processor.GitLabProject{
						PathWithNamespace: "/o/r",
					},
					ObjectAttributes: event_processor.GitLabMergeRequest{
						TargetBranch: "master",
					},
				},
			},
			wantErr: func(t require.TestingT, err error, i ...interface{}) {
				require.Error(t, err)
				require.Contains(t, err.Error(), "codebase with repository path /o/r not found")
			},
		},
		{
			name: "failed to get branch",
			args: gitLabMergeTestArgs{
				body: event_processor.GitLabMergeRequestsEvent{
					Project: event_processor.GitLabProject{
						PathWithNamespace: "/o/r",
					},
				},
			},
			wantErr: func(t require.TestingT, err error, i ...interface{}) {
				require.Error(t, err)
				require.Contains(t, err.Error(), "gitlab target branch empty")
			},
		},
		{
			name: "failed to get repository path",
			args: gitLabMergeTestArgs{
				body: event_processor.GitLabMergeRequestsEvent{},
			},
			wantErr: func(t require.TestingT, err error, i ...interface{}) {
				require.Error(t, err)
				require.Contains(t, err.Error(), "gitlab repository path empty")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body, err := json.Marshal(tt.args.body)
			require.NoError(t, err)

			p := NewEventProcessor(
				fake.NewClientBuilder().WithScheme(scheme).WithObjects(withGitServer(tt.kubeObjects)...).Build(),
				zap.NewNop().Sugar(),
			)

			got, err := p.processMergeEvent(context.Background(), signedWebhook(body), "default")

			tt.wantErr(t, err)
			assert.Equal(t, withWantGitServer(tt.want), got)
		})
	}
}

func TestGitLabEventProcessor_processCommentEvent(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	require.NoError(t, codebaseApi.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	type args struct {
		body any
	}

	tests := []struct {
		name        string
		args        args
		kubeObjects []client.Object
		wantErr     require.ErrorAssertionFunc
		want        *event_processor.EventInfo
	}{
		{
			name: "comment event process successfully",
			args: args{
				body: event_processor.GitLabCommentEvent{
					Project: event_processor.GitLabProject{
						PathWithNamespace: "/o/r",
					},
					MergeRequest: event_processor.GitLabMergeRequest{
						TargetBranch: "master",
						Title:        "fix",
						LastCommit: event_processor.GitLabCommit{
							ID:      "123",
							Message: "commit message",
						},
						SourceBranch: "feature1",
						ChangeNumber: 1,
						Url:          "https://gitlab.example.com/o/r/-/merge_requests/1",
					},
					ObjectAttributes: event_processor.GitLabComment{
						Note: "/recheck",
					},
					User: event_processor.GitLabUser{
						Username:  "glcommenter",
						AvatarUrl: "https://gitlab.com/avatar/glcommenter",
					},
				},
			},
			kubeObjects: []client.Object{createTestCodebase()},
			wantErr:     require.NoError,
			want: &event_processor.EventInfo{
				GitProvider:        event_processor.GitProviderGitLab,
				RepoPath:           "/o/r",
				TargetBranch:       "master",
				Type:               event_processor.EventTypeReviewComment,
				HasPipelineRecheck: true,
				Codebase: &codebaseApi.Codebase{
					ObjectMeta: metav1.ObjectMeta{
						Name:            "test-codebase",
						Namespace:       "default",
						ResourceVersion: "999",
					},
					Spec: codebaseApi.CodebaseSpec{
						GitUrlPath: "/o/r",
						GitServer:  "gitlab",
					},
				},
				PullRequest: &event_processor.PullRequest{
					HeadRef:           "feature1",
					HeadSha:           "123",
					Title:             "fix",
					ChangeNumber:      1,
					LastCommitMessage: "commit message",
					Author:            "glcommenter",
					AuthorAvatarUrl:   "https://gitlab.com/avatar/glcommenter",
					Url:               "https://gitlab.example.com/o/r/-/merge_requests/1",
				},
			},
		},
		{
			name: "comment event process successfully - OkToTestComment",
			args: args{
				body: event_processor.GitLabCommentEvent{
					Project: event_processor.GitLabProject{
						PathWithNamespace: "/o/r",
					},
					MergeRequest: event_processor.GitLabMergeRequest{
						TargetBranch: "master",
						Title:        "fix",
						LastCommit: event_processor.GitLabCommit{
							ID:      "123",
							Message: "commit message",
						},
						SourceBranch: "feature1",
						ChangeNumber: 1,
					},
					ObjectAttributes: event_processor.GitLabComment{
						Note: event_processor.OkToTestComment,
					},
				},
			},
			kubeObjects: []client.Object{createTestCodebase()},
			wantErr:     require.NoError,
			want: &event_processor.EventInfo{
				GitProvider:        event_processor.GitProviderGitLab,
				RepoPath:           "/o/r",
				TargetBranch:       "master",
				Type:               event_processor.EventTypeReviewComment,
				HasPipelineRecheck: true,
				Codebase: &codebaseApi.Codebase{
					ObjectMeta: metav1.ObjectMeta{
						Name:            "test-codebase",
						Namespace:       "default",
						ResourceVersion: "999",
					},
					Spec: codebaseApi.CodebaseSpec{
						GitUrlPath: "/o/r",
						GitServer:  "gitlab",
					},
				},
				PullRequest: &event_processor.PullRequest{
					HeadRef:           "feature1",
					HeadSha:           "123",
					Title:             "fix",
					ChangeNumber:      1,
					LastCommitMessage: "commit message",
				},
			},
		},
		{
			name: "comment event with no recheck",
			args: args{
				body: event_processor.GitLabCommentEvent{
					Project: event_processor.GitLabProject{
						PathWithNamespace: "/o/r",
					},
					MergeRequest: event_processor.GitLabMergeRequest{
						TargetBranch: "master",
						Title:        "fix",
						LastCommit: event_processor.GitLabCommit{
							ID:      "123",
							Message: "commit message",
						},
						SourceBranch: "feature1",
						ChangeNumber: 1,
					},
					ObjectAttributes: event_processor.GitLabComment{
						Note: "no recheck",
					},
				},
			},
			kubeObjects: []client.Object{createTestCodebase()},
			wantErr:     require.NoError,
			want: &event_processor.EventInfo{
				GitProvider:  event_processor.GitProviderGitLab,
				RepoPath:     "/o/r",
				TargetBranch: "master",
				Type:         event_processor.EventTypeReviewComment,
				Codebase: &codebaseApi.Codebase{
					ObjectMeta: metav1.ObjectMeta{
						Name:            "test-codebase",
						Namespace:       "default",
						ResourceVersion: "999",
					},
					Spec: codebaseApi.CodebaseSpec{
						GitUrlPath: "/o/r",
						GitServer:  "gitlab",
					},
				},
				PullRequest: &event_processor.PullRequest{
					HeadRef:           "feature1",
					HeadSha:           "123",
					Title:             "fix",
					ChangeNumber:      1,
					LastCommitMessage: "commit message",
				},
			},
		},
		{
			name: "note not on a merge request is skipped",
			args: args{
				body: event_processor.GitLabCommentEvent{
					Project: event_processor.GitLabProject{
						PathWithNamespace: "/o/r",
					},
				},
			},
			kubeObjects: []client.Object{createTestCodebase()},
			wantErr:     require.NoError,
			want: &event_processor.EventInfo{
				GitProvider: event_processor.GitProviderGitLab,
				RepoPath:    "/o/r",
				Type:        event_processor.EventTypeReviewComment,
			},
		},
		{
			name: "failed to get codebase",
			args: args{
				body: event_processor.GitLabCommentEvent{
					Project: event_processor.GitLabProject{
						PathWithNamespace: "/o/r",
					},
					MergeRequest: event_processor.GitLabMergeRequest{
						TargetBranch: "master",
					},
				},
			},
			wantErr: func(t require.TestingT, err error, i ...interface{}) {
				require.Error(t, err)
				require.Contains(t, err.Error(), "codebase with repository path /o/r not found")
			},
		},
		{
			name: "repository path empty",
			args: args{
				body: event_processor.GitLabCommentEvent{},
			},
			wantErr: func(t require.TestingT, err error, i ...interface{}) {
				require.Error(t, err)
				require.Contains(t, err.Error(), "repository path empty")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body, err := json.Marshal(tt.args.body)
			require.NoError(t, err)

			p := NewEventProcessor(
				fake.NewClientBuilder().WithScheme(scheme).WithObjects(withGitServer(tt.kubeObjects)...).Build(),
				zap.NewNop().Sugar(),
			)

			got, err := p.processCommentEvent(context.Background(), signedWebhook(body), "default")

			tt.wantErr(t, err)
			assert.Equal(t, withWantGitServer(tt.want), got)
		})
	}
}

func TestGitLabEventProcessor_Process(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	require.NoError(t, codebaseApi.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	type args struct {
		body      any
		eventType string
	}

	tests := []struct {
		name        string
		kubeObjects []client.Object
		args        args
		wantErr     require.ErrorAssertionFunc
		want        *event_processor.EventInfo
	}{
		{
			name: "merge event",
			args: args{
				body: event_processor.GitLabMergeRequestsEvent{
					Project: event_processor.GitLabProject{
						PathWithNamespace: "/o/r",
					},
					ObjectAttributes: event_processor.GitLabMergeRequest{
						TargetBranch: "master",
						Title:        "fix",
						LastCommit: event_processor.GitLabCommit{
							ID:      "123",
							Message: "commit message",
						},
						SourceBranch: "feature1",
						ChangeNumber: 1,
					},
				},
			},
			kubeObjects: []client.Object{createTestCodebase()},
			wantErr:     require.NoError,
			want: &event_processor.EventInfo{
				GitProvider:  event_processor.GitProviderGitLab,
				RepoPath:     "/o/r",
				TargetBranch: "master",
				Type:         event_processor.EventTypeMerge,
				Codebase: &codebaseApi.Codebase{
					ObjectMeta: metav1.ObjectMeta{
						Name:            "test-codebase",
						Namespace:       "default",
						ResourceVersion: "999",
					},
					Spec: codebaseApi.CodebaseSpec{
						GitUrlPath: "/o/r",
						GitServer:  "gitlab",
					},
				},
				PullRequest: &event_processor.PullRequest{
					HeadRef:           "feature1",
					HeadSha:           "123",
					Title:             "fix",
					ChangeNumber:      1,
					LastCommitMessage: "commit message",
				},
			},
		},
		{
			name: "comment event",
			args: args{
				eventType: event_processor.GitLabEventTypeCommentAdded,
				body: event_processor.GitLabCommentEvent{
					Project: event_processor.GitLabProject{
						PathWithNamespace: "/o/r",
					},
					MergeRequest: event_processor.GitLabMergeRequest{
						TargetBranch: "master",
						Title:        "fix",
						LastCommit: event_processor.GitLabCommit{
							ID:      "123",
							Message: "commit message",
						},
						SourceBranch: "feature1",
						ChangeNumber: 1,
					},
					ObjectAttributes: event_processor.GitLabComment{
						Note: "/recheck",
					},
				},
			},
			kubeObjects: []client.Object{createTestCodebase()},
			wantErr:     require.NoError,
			want: &event_processor.EventInfo{
				GitProvider:        event_processor.GitProviderGitLab,
				RepoPath:           "/o/r",
				TargetBranch:       "master",
				Type:               event_processor.EventTypeReviewComment,
				HasPipelineRecheck: true,
				Codebase: &codebaseApi.Codebase{
					ObjectMeta: metav1.ObjectMeta{
						Name:            "test-codebase",
						Namespace:       "default",
						ResourceVersion: "999",
					},
					Spec: codebaseApi.CodebaseSpec{
						GitUrlPath: "/o/r",
						GitServer:  "gitlab",
					},
				},
				PullRequest: &event_processor.PullRequest{
					HeadRef:           "feature1",
					HeadSha:           "123",
					Title:             "fix",
					ChangeNumber:      1,
					LastCommitMessage: "commit message",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body, err := json.Marshal(tt.args.body)
			require.NoError(t, err)

			p := NewEventProcessor(
				fake.NewClientBuilder().WithScheme(scheme).WithObjects(withGitServer(tt.kubeObjects)...).Build(),
				zap.NewNop().Sugar(),
			)

			got, err := p.Process(context.Background(), signedWebhook(body).Header, body, "default", tt.args.eventType)

			tt.wantErr(t, err)
			assert.Equal(t, withWantGitServer(tt.want), got)
		})
	}
}
