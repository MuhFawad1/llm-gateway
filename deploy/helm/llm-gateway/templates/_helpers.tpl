{{- define "llm-gateway.name" -}}{{ .Chart.Name }}{{- end -}}
{{- define "llm-gateway.fullname" -}}{{ printf "%s" .Release.Name | trunc 63 | trimSuffix "-" }}{{- end -}}
{{- define "llm-gateway.selectorLabels" -}}
app.kubernetes.io/name: {{ include "llm-gateway.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
{{- define "llm-gateway.labels" -}}
{{ include "llm-gateway.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}
{{/*
One ConfigMap per configuration: the name carries a hash of the config, so pods of each
ReplicaSet keep mounting the config they were built with through a canary and a rollback.
*/}}
{{- define "llm-gateway.configMapName" -}}
{{ include "llm-gateway.fullname" . | trunc 52 | trimSuffix "-" }}-{{ toYaml .Values.config | sha256sum | trunc 10 }}
{{- end -}}
