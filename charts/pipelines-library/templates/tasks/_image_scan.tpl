{{/*
Shared by image-scan-chart and image-scan-remote, the Tasks that scan images of a registry.
The scanners read one Docker config, in the volume docker-config. The step registry-login puts every login of the run there:
those that Tekton made from the secrets of the ServiceAccount, the Secret regcred, and for ECR the one of the AWS role.
*/}}
{{- define "edp-tekton.imageScanVolumes" -}}
- name: regcred
  secret:
    secretName: regcred
    optional: true
    items:
      - key: .dockerconfigjson
        path: config.json
- name: docker-config
  emptyDir: {}
{{ include "edp-tekton.caCertsVolume" (dict "optional" true) }}
{{- end -}}

{{- define "edp-tekton.scannerEnv" -}}
- name: DOCKER_CONFIG
  value: /docker-config
{{ include "edp-tekton.caCertsEnv" . }}
{{- end -}}

{{- define "edp-tekton.scannerVolumeMounts" -}}
- name: docker-config
  mountPath: /docker-config
  readOnly: true
{{ include "edp-tekton.caCertsVolumeMount" . }}
{{- end -}}

{{- define "edp-tekton.registryLoginStep" -}}
- name: registry-login
  image: {{ include "edp-tekton.registry" . }}/amazon/aws-cli:2.41.0
  env:
    - name: AWS_DEFAULT_REGION
      valueFrom:
        configMapKeyRef:
          name: krci-config
          key: aws_region
          optional: true
    - name: CONTAINER_REGISTRY_HOST
      valueFrom:
        configMapKeyRef:
          name: krci-config
          key: container_registry_host
          optional: true
    - name: CONTAINER_REGISTRY_TYPE
      valueFrom:
        configMapKeyRef:
          name: krci-config
          key: container_registry_type
          optional: true
  volumeMounts:
    - name: regcred
      mountPath: /regcred
      readOnly: true
    - name: docker-config
      mountPath: /docker-config
  script: |
    #!/usr/bin/env sh
    set -e
    umask 077

    # Either file can be missing
    cat ~/.docker/config.json /regcred/config.json > /tmp/logins.json 2>/dev/null || true

    if [ "${CONTAINER_REGISTRY_TYPE}" = "ecr" ]; then
      if TOKEN=$(aws ecr get-login-password --region "${AWS_DEFAULT_REGION}"); then
        AUTH=$(printf 'AWS:%s' "${TOKEN}" | base64 -w 0) \
          jq -n '{auths: {(env.CONTAINER_REGISTRY_HOST): {auth: env.AUTH}}}' >> /tmp/logins.json
      else
        echo "[WARN] No ECR login: the ServiceAccount needs an AWS role that can pull images (chart value security.roleArn)"
      fi
    fi

    jq -s '{auths: (map(.auths) | add // {})}' /tmp/logins.json > /docker-config/config.json
{{- end -}}

{{/*
Without a server that answers, Trivy scans on its own, with a database that it downloads in each run.
*/}}
{{- define "edp-tekton.trivyServerArg" -}}
SERVER_ARG=""
if wget -q -T 10 -O /dev/null "${TRIVY_SERVER_URL}/healthz"; then
  SERVER_ARG="--server ${TRIVY_SERVER_URL}"
  echo "[INFO] Using Trivy server: ${TRIVY_SERVER_URL}"
else
  echo "[INFO] No Trivy server answers at '${TRIVY_SERVER_URL}', scanning without one"
fi
{{- end -}}

{{/*
Last step: the reports of the scanned images are uploaded before it fails the Task.
*/}}
{{- define "edp-tekton.notScannedStep" -}}
- name: check-not-scanned
  image: $(params.BASE_IMAGE)
  script: |
    #!/usr/bin/env sh
    if [ -s /workspace/not-scanned.txt ]; then
      echo "[ERROR] These images were not scanned. The log of the scanner has the reason, such as no build yet or no login to the registry:"
      cat /workspace/not-scanned.txt
      exit 1
    fi
{{- end -}}
