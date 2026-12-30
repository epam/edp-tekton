{{/*
Shared by security and cdxgen. cdxgen ends well also when Dependency-Track refuses the SBOM, and it runs project code, which
must not see the API key: it only writes /workspace/bom.json, and a step of its own sends the file.
The step sets DEPTRACK_URL, API_TOKEN, PROJECT_NAME and PROJECT_BRANCH; without a name the project is source, and without
a branch the version is master, as in cdxgen.
*/}}
{{- define "edp-tekton.uploadSbom" -}}
if [ ! -s /workspace/bom.json ]; then
  echo "[INFO] cdxgen made no SBOM, skipping upload"
  exit 0
fi

HTTP_CODE=$(curl -sS -o /tmp/dt-response.json -w '%{http_code}' \
  -X POST "${DEPTRACK_URL%/}/api/v1/bom" \
  -H "X-Api-Key: ${API_TOKEN}" \
  -F "autoCreate=true" \
  --form-string "projectName=${PROJECT_NAME:-source}" \
  --form-string "projectVersion=${PROJECT_BRANCH:-master}" \
  -F "bom=@/workspace/bom.json;type=application/json")

# ${HTTP_CODE%??} drops the last two digits: only 2xx passes
[ "${HTTP_CODE%??}" = 2 ] || { echo "[ERROR] Dependency-Track returned HTTP ${HTTP_CODE}"; cat /tmp/dt-response.json; exit 1; }
{{- end -}}
