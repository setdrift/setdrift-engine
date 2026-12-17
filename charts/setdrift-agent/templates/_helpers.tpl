{{/* the name every object of the release takes */}}
{{- define "setdrift-agent.name" -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* the labels every object carries */}}
{{- define "setdrift-agent.labels" -}}
app.kubernetes.io/name: setdrift-agent
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{/* the labels the Deployment selects its pod by */}}
{{- define "setdrift-agent.selector" -}}
app.kubernetes.io/name: setdrift-agent
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
