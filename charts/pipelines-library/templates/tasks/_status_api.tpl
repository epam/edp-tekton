{{/*
Script imports: os, sys, urllib.parse. Python 3.6 syntax: the GitLab tasks run platform-python.
*/}}
{{- define "edp-tekton.statusApiScript" -}}
def read_token(bound, workspace, fallback):
    path = os.path.join(workspace, "token") if bound == "true" else fallback
    try:
        with open(path) as token_file:
            words = token_file.read().split()
    except OSError:
        words = []
    # http.client prints an invalid header value, with the token, in its error.
    if len(words) != 1:
        sys.exit("No usable token in " + path)
    print("Token file: " + path)
    return words[0]


def source_host(name, source_url):
    source_url = source_url.strip()
    # user@host:path and host:/path are SSH URLs, not host names.
    if "@" not in source_url and ":/" not in source_url:
        source_url = "https://" + source_url
    try:
        url = urllib.parse.urlsplit(source_url)
        host = url.hostname if url.scheme == "https" else None
        port = url.port
    except ValueError:
        host = port = None
    if not host:
        sys.exit("No usable host in {}: an https:// URL or a host name is necessary, "
                 "SSH is not supported".format(name))
    return "{}:{}".format(host, port) if port else host
{{- end -}}

{{/*
Script imports: os, ssl, sys. Python 3.6 syntax: the GitLab tasks run platform-python.
Step volume mount: edp-tekton.gitCustomCAVolumeMount.
*/}}
{{- define "edp-tekton.tlsContextScript" -}}
CUSTOM_CA = "/etc/custom-certs/ca.crt"


def tls_context():
    context = ssl.create_default_context()
    if os.path.exists(CUSTOM_CA) and os.path.getsize(CUSTOM_CA):
        try:
            context.load_verify_locations(CUSTOM_CA)
        except ssl.SSLError as error:
            sys.exit("No usable CA certificate in {}: {}".format(CUSTOM_CA, error))
        # The strict check of Python 3.13 rejects private CAs that Git accepts.
        context.verify_flags &= ~ssl.VERIFY_X509_STRICT
    return context
{{- end -}}

{{/*
Needs edp-tekton.statusApiScript.
*/}}
{{- define "edp-tekton.cloneUrlHostScript" -}}
def clone_url_host(name, clone_url):
    if "<" in clone_url:
        sys.exit(name + " is an example, not a clone URL")
    return source_host(name, clone_url)
{{- end -}}

{{/*
Script imports: http.client, sys. Python 3.6 syntax: the GitLab tasks run platform-python.
Needs edp-tekton.tlsContextScript.
http.client follows no redirect: the token stays on the host.
*/}}
{{- define "edp-tekton.apiRequestScript" -}}
def api_request(host, method, url, headers, body=None):
    # A fake server in tests has no TLS.
    if host.startswith("http://"):
        conn = http.client.HTTPConnection(host[len("http://"):], timeout=60)
    else:
        conn = http.client.HTTPSConnection(host, timeout=60, context=tls_context())
    try:
        conn.request(method, url, body=body, headers=headers)
        resp = conn.getresponse()
        return resp.status, resp.read()
    except (OSError, http.client.HTTPException) as error:
        sys.exit("Request to {} failed: {}".format(host, error))
    finally:
        conn.close()
{{- end -}}
