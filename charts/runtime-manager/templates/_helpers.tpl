{{- define "runtime-manager.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
The full name. The -metrics and -config objects add 8 and 7 characters, so it
is cut at 55 to keep every name within 63.
*/}}
{{- define "runtime-manager.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 55 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 55 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 55 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "runtime-manager.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "runtime-manager.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "runtime-manager.selectorLabels" -}}
app.kubernetes.io/name: {{ include "runtime-manager.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "runtime-manager.image" -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}

{{- define "runtime-manager.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "runtime-manager.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{/*
The config file: config as given, with listen and ops_listen first. They
default to the ports the pod, the Services and the probes use.
*/}}
{{- define "runtime-manager.config" -}}
{{- $cfg := .Values.config | default dict -}}
listen: {{ $cfg.listen | default ":8080" | quote }}
ops_listen: {{ $cfg.ops_listen | default ":9090" | quote }}
{{- $rest := omit $cfg "listen" "ops_listen" -}}
{{- if $rest }}
{{ toYaml $rest }}
{{- end -}}
{{- end -}}

{{/*
The namespaces the pod reads Secrets in, one per line: those of
config.credential_stores.k8s_secret, only when it reads this cluster (no
kubeconfig_path). Empty when the store is off or reads another cluster.
*/}}
{{- define "runtime-manager.secretNamespaces" -}}
{{- $cfg := .Values.config | default dict -}}
{{- $k := dig "credential_stores" "k8s_secret" dict $cfg -}}
{{- if and (kindIs "map" $k) (not $k.kubeconfig_path) -}}
{{- range ($k.namespaces | default list | uniq) }}
{{ . }}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Settings without which the service cannot start. Failing here is clearer than
a pod that crashes.
*/}}
{{- define "runtime-manager.validate" -}}
{{- if not .Values.existingSecret -}}
{{- fail "existingSecret is required: the name of the Secret that holds DATABASE_URL, RUNTIME_MANAGER_DB_KEY and the env vars the config names" -}}
{{- end -}}
{{- $cfg := .Values.config | default dict -}}
{{- $auth := $cfg.auth | default dict -}}
{{- if and (kindIs "map" $auth.oidc) (not $cfg.external_url) -}}
{{- fail "config.external_url is required when config.auth.oidc is set: it builds the login callback URL" -}}
{{- end -}}
{{- if .Values.ingress.enabled -}}
{{- if not .Values.ingress.hosts -}}
{{- fail "ingress.hosts needs at least one host when ingress.enabled is true" -}}
{{- end -}}
{{- range .Values.ingress.hosts -}}
{{- if not .host -}}
{{- fail "ingress.hosts: every entry needs a host" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* The container ports, probes, Services and NetworkPolicy use 8080 and 9090. */ -}}
{{- if and $cfg.listen (not (hasSuffix ":8080" (toString $cfg.listen))) -}}
{{- fail "config.listen must use port 8080 (the chart's container port), e.g. \":8080\" or \"0.0.0.0:8080\"" -}}
{{- end -}}
{{- if and $cfg.ops_listen (not (hasSuffix ":9090" (toString $cfg.ops_listen))) -}}
{{- fail "config.ops_listen must use port 9090 (the chart's ops container port), e.g. \":9090\" or \"0.0.0.0:9090\"" -}}
{{- end -}}
{{- /* Without its own ServiceAccount the Role would be bound to "default", and every pod that uses it could read those Secrets. */ -}}
{{- if and (include "runtime-manager.secretNamespaces" . | trim) (not .Values.serviceAccount.create) (not .Values.serviceAccount.name) -}}
{{- fail "serviceAccount.name is required when serviceAccount.create is false and config.credential_stores.k8s_secret is used in-cluster: the Role must not be bound to the default ServiceAccount" -}}
{{- end -}}
{{- end -}}
