{{/* Common release metadata; each resource declares its component labels. */}}
{{- define "agentrally-operator.labels" -}}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimAll "-._" | quote }}
{{- end -}}

{{- define "agentrally-operator.image" -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) -}}
{{- end -}}
{{- end -}}

{{/* Do not send an old installation's credential to a reconfigured endpoint. */}}
{{- define "agentrally-operator.runtimeSecret" -}}
{{- printf "%s-connector-runtime-%s" .Release.Name (printf "%s|%s" .Values.connector.id .Values.connector.endpoint | sha256sum | trunc 12) -}}
{{- end -}}

{{- define "agentrally-operator.connectorImage" -}}
{{- if .Values.connector.image.digest -}}
{{- printf "%s@%s" .Values.connector.image.repository .Values.connector.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.connector.image.repository (default .Chart.AppVersion .Values.connector.image.tag) -}}
{{- end -}}
{{- end -}}
