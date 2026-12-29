// Package gitserver resolves a repository path or a Codebase to its GitServer:
// name, secret name, clone URL and API token. A webhook signature is checked
// before anything is returned. Gerrit webhooks have no signature.
package gitserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"

	codebaseApi "github.com/epam/edp-codebase-operator/v2/api/v1"
	"github.com/epam/edp-codebase-operator/v2/pkg/util"

	"github.com/epam/edp-tekton/pkg/gitserver/signature"
)

const (
	tokenSecretField   = "token"
	webhookSecretField = util.GitServerSecretWebhookSecretField

	defaultHTTPSPort = 443
)

type Webhook struct {
	// Provider is the provider whose event processor handles the request.
	Provider string
	Header   http.Header
	// Body is the body as received. HMAC signatures cover every byte of it.
	Body []byte
}

type Info struct {
	Name string
	// Provider is one of the codebaseApi.GitProvider* constants (github, gitlab, bitbucket, gerrit).
	Provider string
	// Host is the HTTPS host of the git server, e.g. github.com or git.example.com:8443.
	// The port is present only when httpsPort is set and is not 443.
	Host string
	// SecretName is the name of the GitServer secret: secretRef or nameSshKeySecret, whichever is set.
	SecretName string
	// CloneURL is the URL of the resolved repository: HTTPS with secretRef, SSH with nameSshKeySecret.
	CloneURL string
	// Token is the API token of the GitServer secret, without white space around it. Empty for Gerrit.
	Token       string
	Annotations map[string]string
}

type Resolution struct {
	Codebase  *codebaseApi.Codebase
	GitServer *Info
}

type Resolver struct {
	reader ctrlClient.Reader
	log    *zap.SugaredLogger
}

// NewResolver returns a Resolver. A nil log disables logging.
func NewResolver(reader ctrlClient.Reader, log *zap.SugaredLogger) *Resolver {
	if log == nil {
		log = zap.NewNop().Sugar()
	}

	return &Resolver{reader: reader, log: log}
}

// ResolveRepository resolves the Codebase with the given repository path.
// The path match is case-insensitive.
//
// It fails when the provider of the webhook is not the provider of the
// GitServer, or when the webhook is not signed with secretString of the
// GitServer secret. Gerrit webhooks have no signature.
func (r *Resolver) ResolveRepository(
	ctx context.Context,
	namespace, repoPath string,
	webhook Webhook,
) (*Resolution, error) {
	// The webhook endpoint is public: a webhook without its signature header must cost no Kubernetes API read.
	if webhook.Provider != codebaseApi.GitProviderGerrit {
		if err := signature.RequireHeader(webhook.Provider, webhook.Header); err != nil {
			return nil, fmt.Errorf("failed to check the webhook: %w", err)
		}
	}

	codebase, err := findCodebase(ctx, r.reader, namespace, repoPath, r.log)
	if err != nil {
		return nil, err
	}

	return r.resolve(ctx, namespace, codebase, &webhook)
}

// ResolveCodebase resolves the Codebase with the given name.
// It checks no webhook: do not call it with a name taken from a webhook.
func (r *Resolver) ResolveCodebase(ctx context.Context, namespace, codebaseName string) (*Resolution, error) {
	codebase := &codebaseApi.Codebase{}
	if err := r.reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: codebaseName}, codebase); err != nil {
		return nil, fmt.Errorf("failed to get Codebase %s: %w", codebaseName, err)
	}

	return r.resolve(ctx, namespace, codebase, nil)
}

// Gerrit has no API token: its secret is not read. A nil webhook skips the webhook check.
func (r *Resolver) resolve(
	ctx context.Context,
	namespace string,
	codebase *codebaseApi.Codebase,
	webhook *Webhook,
) (*Resolution, error) {
	gitServer := &codebaseApi.GitServer{}
	if err := r.reader.Get(
		ctx,
		types.NamespacedName{Namespace: namespace, Name: codebase.Spec.GitServer},
		gitServer,
	); err != nil {
		return nil, fmt.Errorf("failed to get GitServer %s: %w", codebase.Spec.GitServer, err)
	}

	// The sender selects the event processor with the request headers, and Gerrit webhooks have no signature.
	if webhook != nil && webhook.Provider != gitServer.Spec.GitProvider {
		return nil, fmt.Errorf(
			"webhook provider %q does not match provider %q of GitServer %s",
			webhook.Provider, gitServer.Spec.GitProvider, gitServer.Name,
		)
	}

	secretName, mode := gitServer.GetSecretNameAndMode()

	info := &Info{
		Name:        gitServer.Name,
		Provider:    gitServer.Spec.GitProvider,
		Host:        httpsHost(gitServer),
		SecretName:  secretName,
		CloneURL:    cloneURL(gitServer, mode, codebase.Spec.GitUrlPath),
		Annotations: gitServer.Annotations,
	}

	if gitServer.Spec.GitProvider == codebaseApi.GitProviderGerrit {
		return &Resolution{Codebase: codebase, GitServer: info}, nil
	}

	secret := &corev1.Secret{}
	if err := r.reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: secretName}, secret); err != nil {
		return nil, fmt.Errorf("failed to get GitServer secret %s: %w", secretName, err)
	}

	if webhook != nil {
		if err := signature.Verify(
			webhook.Provider, webhook.Header, webhook.Body, secret.Data[webhookSecretField],
		); err != nil {
			return nil, fmt.Errorf(
				"failed to check the webhook with key %s of GitServer secret %s: %w", webhookSecretField, secretName, err,
			)
		}
	}

	info.Token = strings.TrimSpace(string(secret.Data[tokenSecretField]))
	if info.Token == "" {
		return nil, fmt.Errorf("token is empty in GitServer secret %s", secretName)
	}

	return &Resolution{Codebase: codebase, GitServer: info}, nil
}

// httpsHost returns host[:port] with the port rule of GitServer.GetHTTPSRepositoryURL.
func httpsHost(gitServer *codebaseApi.GitServer) string {
	port := gitServer.Spec.HttpsPort
	if port == 0 || port == defaultHTTPSPort {
		return gitServer.Spec.GitHost
	}

	return fmt.Sprintf("%s:%d", gitServer.Spec.GitHost, port)
}

func cloneURL(gitServer *codebaseApi.GitServer, mode codebaseApi.GitServerMode, gitURLPath string) string {
	if mode == codebaseApi.GitServerModeHTTPS {
		return gitServer.GetHTTPSRepositoryURL(gitURLPath)
	}

	return sshRepositoryURL(gitServer, gitURLPath)
}

// sshRepositoryURL returns ssh://[user@]host[:port]/path.
// Bitbucket Cloud SSH endpoint: ssh.bitbucket.org.
func sshRepositoryURL(gitServer *codebaseApi.GitServer, gitURLPath string) string {
	host := util.SSHHost(gitServer.Spec.GitProvider, gitServer.Spec.GitHost)

	if gitServer.Spec.SshPort != 0 {
		host = fmt.Sprintf("%s:%d", host, gitServer.Spec.SshPort)
	}

	if gitServer.Spec.GitUser != "" {
		host = gitServer.Spec.GitUser + "@" + host
	}

	return fmt.Sprintf("ssh://%s/%s", host, strings.TrimPrefix(gitURLPath, "/"))
}
