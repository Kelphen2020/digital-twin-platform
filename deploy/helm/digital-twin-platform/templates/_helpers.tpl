{{/* Chart name / fullname / labels (P65.0). */}}
{{- define "dtp.name" -}}
digital-twin-platform
{{- end -}}

{{- define "dtp.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dtp.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "dtp.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dtp.name" .root }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- define "dtp.labels" -}}
helm.sh/chart: {{ include "dtp.chart" .root }}
{{ include "dtp.selectorLabels" . }}
app.kubernetes.io/version: {{ .root.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
{{- end -}}

{{- define "dtp.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (printf "%s-sa" (include "dtp.fullname" .)) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{- define "dtp.secretName" -}}
{{- if .Values.secrets.existingSecret -}}
{{- .Values.secrets.existingSecret -}}
{{- else -}}
{{- include "dtp.fullname" . -}}-secrets
{{- end -}}
{{- end -}}

{{- define "dtp.databaseURL" -}}
{{- if .Values.externalDatabase.enabled -}}
postgres://{{ .Values.externalDatabase.username }}:{{ .Values.secrets.postgresPassword }}@{{ .Values.externalDatabase.host }}:{{ .Values.externalDatabase.port }}/{{ .Values.externalDatabase.database }}?sslmode={{ .Values.externalDatabase.sslmode }}
{{- else -}}
postgres://{{ .Values.postgres.user }}:{{ .Values.secrets.postgresPassword }}@{{ include "dtp.fullname" . }}-postgres:{{ .Values.postgres.port }}/{{ .Values.postgres.database }}?sslmode=disable
{{- end -}}
{{- end -}}

{{- define "dtp.alertmanagerWebhookToken" -}}
{{- if .Values.observability.alertmanager.webhookToken -}}
{{- .Values.observability.alertmanager.webhookToken -}}
{{- else -}}
{{- .Values.secrets.alertWebhookToken -}}
{{- end -}}
{{- end -}}
