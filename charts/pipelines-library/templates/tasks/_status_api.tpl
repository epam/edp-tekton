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
    try:
        # A bare host and user@host:path have no scheme.
        url = urllib.parse.urlsplit(source_url if "://" in source_url else "ssh://" + source_url)
        host = url.hostname
        # An SSH port is not the API port.
        port = url.port if url.scheme == "https" else None
    except ValueError:
        host = port = None
    if not host:
        sys.exit("No usable host in " + name)
    return "{}:{}".format(host, port) if port else host
{{- end -}}
