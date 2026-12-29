# The `edp` interceptor checks the webhook signature

The `edp` interceptor checks the signature of every GitHub, GitLab and Bitbucket webhook. The stock Tekton interceptors (`github`, `gitlab`, `bitbucket`) only filter event types: the chart Triggers set no `secretRef` on them. Exception: the `githubOwners` check, see Consequences.

The stock interceptors run before `edp`, and their `secretRef` is fixed in the Trigger. They cannot take the secret of the GitServer that `edp` resolves. With the check in `edp`, one Trigger set per Git provider serves every GitServer of that provider, each with its own webhook secret.

Rules:

- The key is `secretString` in the secret of the resolved GitServer (`secretRef`).
- GitHub: HMAC-SHA256 of the body, header `X-Hub-Signature-256`. Bitbucket: HMAC-SHA256 of the body, header `X-Hub-Signature`. GitLab: header `X-Gitlab-Token`, equal to `secretString`. Comparisons run in constant time. SHA-1 is rejected.
- Order: signature header present, Codebase lookup, signature check, Git host calls. A GitHub, GitLab or Bitbucket request without the header is rejected before any Kubernetes API read. The check is inside the lookup (`pkg/gitserver`): an event processor gets the Codebase and the token only after the check passes.
- Fail closed: a missing or unreadable secret, an empty `secretString`, a missing header or a wrong signature rejects the event.
- The provider of the event must be the provider of the GitServer. The sender selects the event processor with the request headers, and a request without a provider header goes to Gerrit, which has no signature. A request with the event headers of more than one provider is rejected.
- A GitServer without `secretRef`, or with a `url` that is empty or that the `GitServer` type of the codebase operator refuses, rejects the event of each provider before any secret read.
- Gerrit webhooks are not checked.

## Considered options

- Triggers rendered per GitServer by the chart: misses the GitServers created in the portal.
- Triggers created per GitServer by the operator: needs write access to Triggers and a copy of the chart filters.
- One fixed webhook secret name per provider: all GitServers of a provider share one webhook secret.
- Secret name as a pipeline param: every pipeline must declare it.
- Read access to all secrets in the namespace: too wide for a public webhook handler.

## Consequences

- The interceptor needs read access to the secret of every GitServer. Without it every webhook of that GitServer is rejected, and the interceptor logs an error with the secret name.
- A Trigger without the `edp` interceptor has no signature check. A custom Trigger without `edp` must keep `secretRef` on the stock interceptor.
- The repository path selects the GitServer. When two GitServers have a Codebase with the same path, the webhooks of one of them are rejected. The admission webhook of the codebase operator rejects such a Codebase, by an exact-case comparison; the interceptor lookup is case-insensitive.
- The lookup, the check and the Git host calls share the 3 second limit of the interceptor.
- The clone URL and the secret name of a run come from the `gitServer` extensions, not from the payload. A custom Trigger without `secretRef` on the stock interceptor must take both from the extensions: with a URL from the payload and a fixed secret name, the holder of one webhook secret can send the credentials of another GitServer to a URL of their choice.
- `githubOwners` stays in the stock `github` interceptor and calls GitHub with a token before `edp` runs. When it is enabled, the `github-review` Trigger names `githubOwners.secretName` for the token and for `secretRef`: the stock interceptor checks the signature before the call, then `edp` checks it again. The check covers one GitHub GitServer: review events signed with another `secretString` are rejected, and events of a GitServer with the same `secretString` are checked with the token of `githubOwners.secretName`.
