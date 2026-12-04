{{/* Chart name, truncated to fit Kubernetes name limits. */}}
{{- define "kube-compose.name" -}}
{{- .Chart.Name | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Prefix for every object the chart creates: the release name, plus the chart name unless the release name already contains it. */}}
{{- define "kube-compose.fullname" -}}
{{- if contains .Chart.Name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}

{{- define "kube-compose.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "kube-compose.labels" -}}
helm.sh/chart: {{ include "kube-compose.chart" . }}
app.kubernetes.io/name: {{ include "kube-compose.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/* Selector labels for one component (pass a dict with "ctx" and "component"). */}}
{{- define "kube-compose.selectorLabels" -}}
app.kubernetes.io/name: {{ include "kube-compose.name" .ctx }}
app.kubernetes.io/instance: {{ .ctx.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{- define "kube-compose.componentLabels" -}}
{{ include "kube-compose.labels" .ctx }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{/* ---- buildkitd ---------------------------------------------------------- */}}

{{- define "kube-compose.buildkitd.name" -}}
{{- printf "%s-buildkitd" (include "kube-compose.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "kube-compose.buildkitd.serviceAccountName" -}}
{{- include "kube-compose.buildkitd.name" . }}
{{- end }}

{{/* Secret the build controller writes with the buildkitd server certificate. */}}
{{- define "kube-compose.buildkitd.tlsSecretName" -}}
{{- printf "%s-tls" (include "kube-compose.buildkitd.name" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "kube-compose.buildkitd.rootless" -}}
{{- if eq .Values.buildkit.securityMode "rootless" }}true{{ end }}
{{- end }}

{{- define "kube-compose.buildkitd.image" -}}
{{- $tag := .Values.buildkit.image.tag }}
{{- if include "kube-compose.buildkitd.rootless" . }}{{ $tag = printf "%s-rootless" $tag }}{{ end }}
{{- printf "%s:%s" .Values.buildkit.image.repository $tag }}
{{- end }}

{{/* Data directory, socket and config path differ between the rootless and rootful images. */}}
{{- define "kube-compose.buildkitd.dataDir" -}}
{{- if include "kube-compose.buildkitd.rootless" . }}/home/user/.local/share/buildkit{{ else }}/var/lib/buildkit{{ end }}
{{- end }}

{{- define "kube-compose.buildkitd.socket" -}}
{{- if include "kube-compose.buildkitd.rootless" . }}unix:///run/user/1000/buildkit/buildkitd.sock{{ else }}unix:///run/buildkit/buildkitd.sock{{ end }}
{{- end }}

{{- define "kube-compose.buildkitd.port" -}}1234{{- end }}

{{/* Pod Security enforce level for the release namespace (design 8.2). */}}
{{- define "kube-compose.podSecurityEnforce" -}}
{{- if include "kube-compose.buildkitd.rootless" . }}baseline{{ else }}privileged{{ end }}
{{- end }}

{{/* ---- build controller ------------------------------------------------------ */}}

{{- define "kube-compose.controller.name" -}}
{{- printf "%s-controller" (include "kube-compose.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "kube-compose.controller.image" -}}
{{- printf "%s:%s" .Values.controller.image.repository (.Values.controller.image.tag | default .Chart.AppVersion) }}
{{- end }}
