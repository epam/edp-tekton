{{/*
Shell function setup_git_auth URL, shared by the git-clone and git-cli scripts.
https:// URL: credential helper and private CA for the host of the URL.
Any other URL: the ssh-directory workspace is copied to ~/.ssh.
Step environment: PARAM_USER_HOME, WORKSPACE_SSH_DIRECTORY_BOUND, WORKSPACE_SSH_DIRECTORY_PATH.
Step volume mount: edp-tekton.gitCustomCAVolumeMount.
*/}}
{{- define "edp-tekton.gitAuthScript" -}}
setup_git_auth() {
  # git-init ignores spaces around the URL.
  GIT_AUTH_URL="$(printf '%s' "$1" | tr -d ' \t\r\n')"
  case "${GIT_AUTH_URL}" in
    https://*) setup_git_https "${GIT_AUTH_URL}" ;;
    *) setup_git_ssh ;;
  esac
}

setup_git_ssh() {
  if [ "${WORKSPACE_SSH_DIRECTORY_BOUND}" = "true" ] ; then
    cp -R "${WORKSPACE_SSH_DIRECTORY_PATH}" "${PARAM_USER_HOME}"/.ssh
    chmod 700 "${PARAM_USER_HOME}"/.ssh
    echo "" >> "${PARAM_USER_HOME}"/.ssh/id_rsa
    chmod -R 400 "${PARAM_USER_HOME}"/.ssh/*
  fi
}

setup_git_https() {
  # The form that the credential helper compares with.
  GIT_AUTH_HOST="${1#https://}"
  GIT_AUTH_HOST="${GIT_AUTH_HOST%%[/?#]*}"
  GIT_AUTH_HOST="$(printf '%s' "${GIT_AUTH_HOST##*@}" | tr 'A-Z' 'a-z')"
  GIT_AUTH_HOST="${GIT_AUTH_HOST%:443}"
  export GIT_AUTH_HOST

  if [ "${WORKSPACE_SSH_DIRECTORY_BOUND}" = "true" ] ; then
    # The token must stay out of variables of this script: it can run with set -x.
    cat > "${PARAM_USER_HOME}/.git-auth-helper" <<'EOF'
#!/usr/bin/env sh
# A pull request can name any host in .gitmodules: answer only for GIT_AUTH_HOST.
set +x -eu
[ "$1" = "get" ] || exit 0

protocol=""
host=""
while IFS='=' read -r key value ; do
  case "${key}" in
    protocol) protocol="${value}" ;;
    host) host="$(printf '%s' "${value}" | tr 'A-Z' 'a-z')" ;;
  esac
done
[ "${protocol}" = "https" ] && [ -n "${host}" ] && [ "${host%:443}" = "${GIT_AUTH_HOST}" ] || exit 0

if [ ! -s "${WORKSPACE_SSH_DIRECTORY_PATH}/username" ] || [ ! -s "${WORKSPACE_SSH_DIRECTORY_PATH}/token" ] ; then
  echo "The Git secret has no username or token" >&2
  exit 0
fi
# The values go from file to stdout, never through a variable or an argument.
printf 'username='
tr -d '\r\n' < "${WORKSPACE_SSH_DIRECTORY_PATH}/username"
printf '\npassword='
tr -d '\r\n' < "${WORKSPACE_SSH_DIRECTORY_PATH}/token"
printf '\n'
EOF
    chmod 700 "${PARAM_USER_HOME}/.git-auth-helper"
    git config --global --add credential.helper "${PARAM_USER_HOME}/.git-auth-helper"
  fi

  # A CA from the .gitconfig of the basic-auth workspace has priority.
  if [ -s /etc/custom-certs/ca.crt ] && ! git config --get-urlmatch http.sslCAInfo "https://${GIT_AUTH_HOST}/" > /dev/null ; then
    # http.sslCAInfo replaces the system roots: the bundle has both.
    for system_roots in /etc/ssl/certs/ca-certificates.crt /etc/ssl/cert.pem /etc/pki/tls/certs/ca-bundle.crt ; do
      if [ -s "${system_roots}" ] ; then
        cat "${system_roots}"
        echo ""
        break
      fi
    done > "${PARAM_USER_HOME}/.git-auth-ca.crt"
    cat /etc/custom-certs/ca.crt >> "${PARAM_USER_HOME}/.git-auth-ca.crt"
    git config --global "http.https://${GIT_AUTH_HOST}/.sslCAInfo" "${PARAM_USER_HOME}/.git-auth-ca.crt"
  fi
}
{{- end -}}

{{- define "edp-tekton.gitCustomCAVolume" -}}
- name: custom-ca
  secret:
    secretName: custom-ca-certificates
    optional: true
    items:
      - key: ca.crt
        path: ca.crt
{{- end -}}

{{- define "edp-tekton.gitCustomCAVolumeMount" -}}
- name: custom-ca
  mountPath: /etc/custom-certs
  readOnly: true
{{- end -}}
