{{/*
Base name of the chart.
*/}}
{{- define "sage.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Fully qualified app name, used as the prefix for every namespaced resource.
*/}}
{{- define "sage.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "sage.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "sage.labels" -}}
helm.sh/chart: {{ include "sage.chart" . }}
{{ include "sage.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "sage.selectorLabels" -}}
app.kubernetes.io/name: {{ include "sage.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/*
Per-component names. Namespaced resources (Deployment, Service, ServiceAccount,
ConfigMap, Secret) only need to be unique within the release's namespace, so
release-name-based uniqueness is enough.
*/}}
{{- define "sage.backend.fullname" -}}
{{- printf "%s-backend" (include "sage.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "sage.mcpExecute.fullname" -}}
{{- printf "%s-mcp-execute-server" (include "sage.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "sage.backend.selectorLabels" -}}
{{ include "sage.selectorLabels" . }}
app.kubernetes.io/component: backend
{{- end -}}

{{- define "sage.mcpExecute.selectorLabels" -}}
{{ include "sage.selectorLabels" . }}
app.kubernetes.io/component: mcp-execute-server
{{- end -}}

{{/*
ClusterRole/ClusterRoleBinding names are cluster-scoped, so release-name
uniqueness alone isn't enough — two installs of this chart into different
namespaces would otherwise collide on the same ClusterRole name. Fold the
namespace in too.
*/}}
{{- define "sage.rbac.backend.name" -}}
{{- printf "%s-%s-backend" (include "sage.fullname" .) .Release.Namespace | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "sage.rbac.mcpExecute.name" -}}
{{- printf "%s-%s-mcp-execute-server" (include "sage.fullname" .) .Release.Namespace | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Name of the Secret holding DATABASE_URL / SLACK_BOT_TOKEN / SLACK_SIGNING_SECRET
/ MCP_EXECUTE_TOKEN — either the chart-managed one, or a pre-existing Secret
the caller points at via secrets.existingSecret. Every template that needs
this Secret's name should call this helper rather than hardcoding either form,
so the two paths (chart-managed vs. bring-your-own) stay a single call site.
*/}}
{{- define "sage.secretName" -}}
{{- .Values.secrets.existingSecret | default (printf "%s-secrets" (include "sage.fullname" .)) -}}
{{- end -}}

{{/*
In-cluster DNS name of the bundled Postgres, when postgresql.enabled=true.
Fixed rather than derived from the Bitnami subchart's own fullname logic —
simpler, at the cost of two SAGE installs in the same namespace colliding on
this Service name (acceptable: SAGE is a platform-level singleton per
namespace, not a multi-tenant app).
*/}}
{{- define "sage.postgresqlHost" -}}
{{- .Values.postgresql.fullnameOverride -}}
{{- end -}}

{{/*
DATABASE_URL as a literal connection string. This helper is only used by
templates/secret.yaml when the chart manages the Secret (i.e. when
secrets.existingSecret is unset).
*/}}
{{- define "sage.databaseUrl" -}}
{{- if .Values.postgresql.enabled -}}
postgres://{{ .Values.postgresql.auth.username }}:{{ .Values.postgresql.auth.password | urlquery }}@{{ include "sage.postgresqlHost" . }}:5432/{{ .Values.postgresql.auth.database }}?sslmode=disable
{{- else -}}
{{- required "externalDatabase.url is required when postgresql.enabled=false and neither externalDatabase.existingSecret nor secrets.existingSecret is set" .Values.externalDatabase.url -}}
{{- end -}}
{{- end -}}

{{/*
Validates remediation.mode at render time instead of letting an invalid
value reach the running app (where settings.Load() would only catch it as a
log.Fatal crash-loop after the pod already started). Mirrors the same
fail-closed rule gate.Evaluate itself enforces in Go.
*/}}
{{- define "sage.validatedMode" -}}
{{- if or (eq .Values.remediation.mode "auto") (eq .Values.remediation.mode "manual") -}}
{{- .Values.remediation.mode -}}
{{- else -}}
{{- fail (printf "remediation.mode must be exactly \"auto\" or \"manual\", got %q" .Values.remediation.mode) -}}
{{- end -}}
{{- end -}}

{{/*
In-cluster URL of the MCP execute server — the value backend/ uses to reach
it. ClusterIP-only, never exposed externally (see templates/service-mcp-execute.yaml).
*/}}
{{- define "sage.mcpExecuteUrl" -}}
http://{{ include "sage.mcpExecute.fullname" . }}:{{ .Values.mcpExecute.port }}
{{- end -}}

{{/*
Per-component names for mcp-readonly-server and ai/, following the exact
same pattern as sage.mcpExecute.fullname / sage.mcpExecute.selectorLabels.
*/}}
{{- define "sage.mcpReadonly.fullname" -}}
{{- printf "%s-mcp-readonly-server" (include "sage.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "sage.mcpReadonly.selectorLabels" -}}
{{ include "sage.selectorLabels" . }}
app.kubernetes.io/component: mcp-readonly-server
{{- end -}}

{{- define "sage.rbac.mcpReadonly.name" -}}
{{- printf "%s-%s-mcp-readonly-server" (include "sage.fullname" .) .Release.Namespace | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "sage.mcpReadonlyUrl" -}}
http://{{ include "sage.mcpReadonly.fullname" . }}:{{ .Values.mcpReadonly.port }}
{{- end -}}

{{- define "sage.ai.fullname" -}}
{{- printf "%s-ai" (include "sage.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "sage.ai.selectorLabels" -}}
{{ include "sage.selectorLabels" . }}
app.kubernetes.io/component: ai
{{- end -}}

{{/*
In-cluster URL backend/ listens on — ai/ uses this to POST diagnoses back.
*/}}
{{- define "sage.backendCallbackUrl" -}}
http://{{ include "sage.backend.fullname" . }}:{{ .Values.backend.port }}
{{- end -}}

{{/*
In-cluster NATS URL. fullnameOverride pins this to a fixed name (same
approach as sage.postgresqlHost) so it doesn't depend on the nats
subchart's own fullname logic.
*/}}
{{- define "sage.natsUrl" -}}
nats://{{ .Values.nats.fullnameOverride }}:4222
{{- end -}}

{{/*
One container env entry sourced from a single key of the chart's Secret (or the
bring-your-own secrets.existingSecret), under the same name as the key. Call as
  include "sage.secretEnv" (dict "ctx" . "key" "DATABASE_URL")
and add "optional" true for keys that may be absent. Deployments list the keys
they read with this instead of envFrom of the whole Secret, which would hand
every pod every credential.
*/}}
{{- define "sage.secretEnv" -}}
- name: {{ .key }}
  valueFrom:
    secretKeyRef:
      name: {{ include "sage.secretName" .ctx }}
      key: {{ .key }}
      {{- if .optional }}
      optional: true
      {{- end }}
{{- end -}}

{{/*
Inert stand-ins for the variables settings.Load() insists on although a given
binary never uses them (see the mcp Deployments). A literal, never the real
credential. Call as include "sage.unusedEnv" (list "DATABASE_URL" ...).
*/}}
{{- define "sage.unusedEnv" -}}
{{- range . }}
- name: {{ . }}
  value: "unused-by-this-component"
{{- end }}
{{- end -}}

{{/*
Fails the render when natsToken and the bundled NATS disagree: a chart value
cannot switch another chart's values, so the server half lives in
values-nats-auth.yaml. A token the server does not require is sent for nothing;
a server that requires one nobody was given refuses every client. An external
NATS (nats.enabled=false) is outside this chart, and with secrets.existingSecret
the token is in the admin's Secret, so the token itself is not checked there.

When the overlay is in use the NATS pod must also read the token from the Secret
this release actually has (sage.secretName: <release>-sage-secrets, or
secrets.existingSecret). The overlay can only hard-code the name for a release
called "sage", and a pod that references a missing Secret never starts, which
takes incidents and chat down together, so the names are compared here.
*/}}
{{- define "sage.natsAuthCheck" -}}
{{- if .Values.nats.enabled -}}
{{- $required := false -}}
{{- if .Values.nats.config.merge -}}{{- if .Values.nats.config.merge.authorization -}}{{- $required = true -}}{{- end -}}{{- end -}}
{{- if and .Values.natsToken (not $required) -}}
{{- fail "natsToken is set but the bundled NATS does not require it: add -f helm/values-nats-auth.yaml (or set nats.enabled=false for an external NATS)" -}}
{{- end -}}
{{- if and $required (not .Values.natsToken) (not .Values.secrets.existingSecret) -}}
{{- fail "the bundled NATS requires a token (helm/values-nats-auth.yaml) but natsToken is empty: set natsToken, or secrets.existingSecret with NATS_TOKEN in it" -}}
{{- end -}}
{{- if $required -}}
{{- $want := include "sage.secretName" . -}}
{{- $have := dig "container" "env" "NATS_TOKEN" "valueFrom" "secretKeyRef" "name" "" .Values.nats -}}
{{- if ne $have $want -}}
{{- fail (printf "the NATS pod reads NATS_TOKEN from Secret %q (helm/values-nats-auth.yaml), but this release's Secret is %q: add --set nats.container.env.NATS_TOKEN.valueFrom.secretKeyRef.name=%s" $have $want $want) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
