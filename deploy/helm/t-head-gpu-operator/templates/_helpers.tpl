{{- define "tgo.namespace" -}}
{{- .Values.namespace | default .Release.Namespace -}}
{{- end -}}

{{- define "tgo.labels" -}}
app.kubernetes.io/part-of: t-head-gpu-operator
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end -}}

{{- define "tgo.selectorLabels" -}}
app.kubernetes.io/name: t-head-gpu-operator
{{- end -}}
