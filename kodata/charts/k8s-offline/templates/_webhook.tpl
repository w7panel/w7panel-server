{{- define "helm.webhookAgentTarget" -}}
{{- if and (include "helm.agentWebhookEnabled" .) (ne .Values.webhook.agentMode "stage") -}}true{{- end -}}
{{- end -}}

{{- define "helm.webhookOwnership" -}}
annotations:
  meta.helm.sh/release-name: {{ .root.Release.Name | quote }}
  meta.helm.sh/release-namespace: {{ .root.Release.Namespace | quote }}
  {{- if .certificate }}
  cert-manager.io/inject-ca-from: {{ printf "%s/%s" .root.Release.Namespace .certificate | quote }}
  {{- end }}
labels:
  app.kubernetes.io/managed-by: Helm
{{- end -}}

{{- define "helm.panelWebhookOwnership" -}}
{{- $certificate := "" -}}
{{- if and (not .Values.childPanel.enabled) .Values.webhook.certManager.enabled -}}
  {{- $full := include "helm.fullname" . -}}
  {{- if include "helm.webhookAgentTarget" . -}}
    {{- $certificate = printf "%s-agent-webhook" $full -}}
  {{- else -}}
    {{- $certificate = default (printf "%s-webhook-tls" $full) .Values.webhook.certManager.certificate.name -}}
  {{- end -}}
{{- end -}}
{{- include "helm.webhookOwnership" (dict "root" . "certificate" $certificate) -}}
{{- end -}}

{{- define "helm.panelWebhookClient" -}}
{{- $full := include "helm.fullname" . -}}
service:
  {{- if include "helm.webhookAgentTarget" . }}
  name: {{ $full }}-agent-webhook
  port: 9444
  {{- else }}
  name: {{ $full }}
  port: 9443
  {{- end }}
  namespace: {{ .Release.Namespace | quote }}
  path: /mutate
{{- end -}}

{{- define "helm.panelWebhookNamespaceSelector" -}}
matchExpressions:
  - key: kubernetes.io/metadata.name
    operator: Exists
{{- end -}}

{{- define "helm.renderWebhook" -}}
{{- $manifest := .manifest | fromYaml }}
{{- $wanted := first $manifest.webhooks }}
{{- $live := lookup "admissionregistration.k8s.io/v1" "MutatingWebhookConfiguration" "" $manifest.metadata.name }}
{{- $active := false }}
{{- if $live }}
  {{- $annotations := $live.metadata.annotations | default dict }}
  {{- if and (eq (get $annotations "meta.helm.sh/release-name") .root.Release.Name) (eq (get $annotations "meta.helm.sh/release-namespace") .root.Release.Namespace) (eq (len (default list $live.webhooks)) 1) }}
    {{- $existing := first $live.webhooks }}
    {{- $active = not (empty $existing.clientConfig.caBundle) }}
    {{- range $condition := $existing.matchConditions }}
      {{- if eq $condition.expression "false" }}
        {{- $active = false }}
      {{- end }}
    {{- end }}
    {{- if $active }}
      {{- $caSource := "cert-manager.io/inject-ca-from" }}
      {{- if and (eq (toJson $existing.clientConfig.service) (toJson $wanted.clientConfig.service)) (eq (get $annotations $caSource) (get $manifest.metadata.annotations $caSource)) }}
        {{- $_ := set $wanted.clientConfig "caBundle" $existing.clientConfig.caBundle }}
      {{- else }}
        {{- /* Keep the working endpoint, trust and bootstrap guard until the new listener is verified. */}}
        {{- $_ := set $wanted "clientConfig" $existing.clientConfig }}
        {{- $_ := set $wanted "matchConditions" ($existing.matchConditions | default list) }}
        {{- if hasKey $annotations $caSource }}
          {{- $_ := set $manifest.metadata.annotations $caSource (get $annotations $caSource) }}
        {{- else }}
          {{- $_ := unset $manifest.metadata.annotations $caSource }}
        {{- end }}
      {{- end }}
    {{- end }}
  {{- end }}
{{- end }}
{{- if not $active }}
  {{- $_ := set $wanted "matchConditions" (append $wanted.matchConditions (dict "name" "webhook-await-ready" "expression" "false")) }}
{{- end }}
{{ toYaml $manifest }}
{{- end -}}
