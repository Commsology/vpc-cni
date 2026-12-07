{{- define "rovs-vpc-cni-lite.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "rovs-vpc-cni-lite.fullname" -}}
{{- default .Release.Name .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "rovs-vpc-cni-lite.labels" -}}
app.kubernetes.io/name: {{ include "rovs-vpc-cni-lite.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Image reference: repository@digest when a digest is set, else repository:tag.
A digest cannot be moved by a later push; a tag can.
*/}}
{{- define "rovs-vpc-cni-lite.image" -}}
{{- if .digest -}}
{{ .repository }}@{{ .digest }}
{{- else -}}
{{ .repository }}:{{ .tag }}
{{- end -}}
{{- end }}

{{/*
Flow monitoring names. The collector Service name is also the agents' target
and the BFF's collector URL.
*/}}
{{- define "rovs-vpc-cni-lite.flowAgentName" -}}
{{ include "rovs-vpc-cni-lite.fullname" . }}-flow-agent
{{- end }}
{{- define "rovs-vpc-cni-lite.flowCollectorName" -}}
{{ include "rovs-vpc-cni-lite.fullname" . }}-flow-collector
{{- end }}
{{- define "rovs-vpc-cni-lite.flowTokenSecretName" -}}
{{ include "rovs-vpc-cni-lite.fullname" . }}-flow-api-token
{{- end }}
{{- define "rovs-vpc-cni-lite.flowCollectorHost" -}}
{{ include "rovs-vpc-cni-lite.flowCollectorName" . }}.{{ .Release.Namespace }}.svc
{{- end }}
{{/* Where the collector and the BFF mount the API token Secret. */}}
{{- define "rovs-vpc-cni-lite.flowTokenDir" -}}
/etc/flow-api-token
{{- end }}

{{/*
FLOW_FILTER_RULES for the flow agent: one Reject rule for every (range, peer
range) pair of flowMonitoring.internalRanges, then Accept for every other IPv4
and IPv6 flow (the agent drops a flow that matches no rule). Empty when there
are no ranges: the agent then keeps every flow.

The agent's kernel filter keys rules by ip_cidr alone and checks the peer
against one set holding every rule's peer_cidr. So the pairs become one entry
per range, each rejecting a flow whose other end is in any of the ranges:
exactly "both ends internal". The filter holds 16 entries, so at most 14 ranges.
*/}}
{{- define "rovs-vpc-cni-lite.flowFilterRules" -}}
{{- $ranges := uniq .Values.flowMonitoring.internalRanges -}}
{{- if gt (len $ranges) 14 -}}
{{- fail (printf "flowMonitoring.internalRanges lists %d ranges; at most 14 fit the agent's kernel filter (16 entries, two of them the default accepts)" (len $ranges)) -}}
{{- end -}}
{{- range $ranges -}}
{{- if not (regexMatch "^[0-9a-fA-F:.]+/[0-9]{1,3}$" (toString .)) -}}
{{- fail (printf "flowMonitoring.internalRanges: %q is not a CIDR (address/prefix length)" (toString .)) -}}
{{- end -}}
{{- end -}}
{{- if $ranges -}}
{{- $rules := list -}}
{{- range $a := $ranges -}}
{{- range $b := $ranges -}}
{{- $rules = append $rules (dict "ip_cidr" $a "peer_cidr" $b "action" "Reject") -}}
{{- end -}}
{{- end -}}
{{- $rules = append $rules (dict "ip_cidr" "0.0.0.0/0" "action" "Accept") -}}
{{- $rules = append $rules (dict "ip_cidr" "::/0" "action" "Accept") -}}
{{- toJson $rules -}}
{{- end -}}
{{- end }}

{{/*
STORE_MAX_BYTES for the flow collector: 9/10 of flowMonitoring.collector.storage,
leaving room for the file system and the hour being written.
*/}}
{{- define "rovs-vpc-cni-lite.flowStoreMaxBytes" -}}
{{- $s := toString .Values.flowMonitoring.collector.storage -}}
{{- if not (regexMatch "^[1-9][0-9]*(Mi|Gi|Ti)$" $s) -}}
{{- fail (printf "flowMonitoring.collector.storage must be a whole number of Mi, Gi or Ti (for example 10Gi), got %q" $s) -}}
{{- end -}}
{{- $n := regexFind "^[0-9]+" $s | int64 -}}
{{- $unit := dict "Mi" 1048576 "Gi" 1073741824 "Ti" 1099511627776 -}}
{{- $bytes := mul $n (get $unit (regexFind "[A-Za-z]+$" $s)) -}}
{{- div (mul $bytes 9) 10 -}}
{{- end }}

{{- define "rovs-vpc-cni-lite.flowCollectorCASecret" -}}
{{ include "rovs-vpc-cni-lite.flowCollectorName" . }}-ca
{{- end }}

{{- define "rovs-vpc-cni-lite.flowCollectorServingSecret" -}}
{{ include "rovs-vpc-cni-lite.flowCollectorName" . }}-serving
{{- end }}
