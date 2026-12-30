{{- define "hikyo.name" -}}
{{- .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "hikyo.fullname" -}}
{{- printf "%s-%s" .Release.Name (include "hikyo.name" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "hikyo.labels" -}}
app.kubernetes.io/name: {{ include "hikyo.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" | quote }}
{{- end -}}

{{- define "hikyo.operator.fullname" -}}
{{- printf "%s-operator" (include "hikyo.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "hikyo.storage.name" -}}
{{- printf "%s-storage" (include "hikyo.fullname" . | trunc 55 | trimSuffix "-") -}}
{{- end -}}

{{/*
The image every Hikyo container in the server Deployment runs. Once the security
maintenance coordinator has replaced it, helm upgrade keeps that image, so an
unchanged values file never moves the server back. securityMaintenance.keepLiveImage=false
is the deliberate way to apply image.digest instead; NOTES.txt warns when it was not
applied. lookup returns nothing under helm template or a client-side dry run: those
render image.digest.
*/}}
{{- define "hikyo.server.image" -}}
{{- $image := printf "%s@%s" .Values.image.repository (required "image.digest is required" .Values.image.digest) -}}
{{- $maintenance := .Values.securityMaintenance | default dict -}}
{{- if and (include "hikyo.maintenance.enabled" .) (ne (toString $maintenance.keepLiveImage) "false") -}}
  {{- $live := lookup "apps/v1" "Deployment" .Release.Namespace (include "hikyo.fullname" .) | default dict -}}
  {{- if dig "spec" "template" "metadata" "annotations" "hikyo.dev/security-release-manifest" "" $live -}}
    {{- $pinned := printf "^%s@sha256:[0-9a-f]{64}$" (regexQuoteMeta .Values.image.repository) -}}
    {{- range $live.spec.template.spec.containers -}}
      {{- if and (eq .name "server") (regexMatch $pinned .image) -}}
        {{- $image = .image -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- $image -}}
{{- end -}}

{{/*
The coordinator's image. Its CronJob moves only after a proven healthy run, so a helm
upgrade keeps the CronJob's live image: the live Deployment can run an unproven target
while an update is failing. Without a CronJob yet it takes the server image.
*/}}
{{- define "hikyo.coordinator.image" -}}
{{- $image := include "hikyo.server.image" . -}}
{{- $maintenance := .Values.securityMaintenance | default dict -}}
{{- if ne (toString $maintenance.keepLiveImage) "false" -}}
  {{- $live := lookup "batch/v1" "CronJob" .Release.Namespace (include "hikyo.coordinator.name" .) | default dict -}}
  {{- $pinned := printf "^%s@sha256:[0-9a-f]{64}$" (regexQuoteMeta .Values.image.repository) -}}
  {{- range dig "spec" "jobTemplate" "spec" "template" "spec" "containers" (list) $live -}}
    {{- if and (eq .name "coordinator") (regexMatch $pinned .image) -}}
      {{- $image = .image -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- $image -}}
{{- end -}}

{{/*
Coordinator object names. A CronJob name is limited to 52 characters, so a long release
prefix is cut and suffixed with a hash of the full name, keeping releases in one namespace
apart. The same names appear in the Role's resourceNames and in the config.
*/}}
{{- define "hikyo.coordinator.prefix" -}}
{{- $full := include "hikyo.fullname" .root -}}
{{- if le (len $full) (int .max) -}}
{{- $full -}}
{{- else -}}
{{- printf "%s-%s" ($full | trunc (sub .max 9 | int) | trimSuffix "-") ($full | sha256sum | trunc 8) -}}
{{- end -}}
{{- end -}}

{{- define "hikyo.coordinator.name" -}}
{{- printf "%s-security-maintenance" (include "hikyo.coordinator.prefix" (dict "root" . "max" 30)) -}}
{{- end -}}

{{- define "hikyo.coordinator.stage" -}}
{{- printf "%s-security-stage" (include "hikyo.coordinator.prefix" (dict "root" . "max" 40)) -}}
{{- end -}}

{{- define "hikyo.coordinator.status" -}}
{{- printf "%s-security-status" (include "hikyo.coordinator.prefix" (dict "root" . "max" 40)) -}}
{{- end -}}

{{/*
Prints "true" when security maintenance is in effect: securityMaintenance.enabled (on by
default) and upgrade.unattended.enabled (the operator's explicit choice). Without
unattended upgrades the chart renders as it did before security maintenance existed.
Tolerates --reuse-values.
*/}}
{{- define "hikyo.maintenance.enabled" -}}
{{- if and (.Values.securityMaintenance | default dict).enabled (((.Values.upgrade | default dict).unattended | default dict).enabled) -}}true{{- end -}}
{{- end -}}

{{/*
The feed trust root: the root.json shipped in this chart (files/security-feed-root.json,
committed by the maintainers' key ceremony), unless securityMaintenance.coordinator.feedRoot
overrides it. Never fetched from the feed it authorizes. Empty when neither exists.
*/}}
{{- define "hikyo.coordinator.feedRoot" -}}
{{- $coordinator := (.Values.securityMaintenance | default dict).coordinator | default dict -}}
{{- $coordinator.feedRoot | default (.Files.Get "files/security-feed-root.json") -}}
{{- end -}}

{{/*
Prints "true" when the in-cluster coordinator is effective: security maintenance is in
effect, the coordinator is enabled and a feed root exists. Without a root it renders
nothing and never fails an install or upgrade; NOTES.txt says why.
*/}}
{{- define "hikyo.coordinator.enabled" -}}
{{- $coordinator := (.Values.securityMaintenance | default dict).coordinator | default dict -}}
{{- if and (include "hikyo.maintenance.enabled" .) $coordinator.enabled (include "hikyo.coordinator.feedRoot" . | trim) -}}true{{- end -}}
{{- end -}}

{{/* Labels differ from the server's name label, so neither its Service nor its NetworkPolicy selects these pods. */}}
{{- define "hikyo.coordinator.podLabels" -}}
app.kubernetes.io/name: {{ include "hikyo.name" . }}-security-maintenance
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/*
Pod spec of the CronJob and of the enrollment hook. The state volume's root belongs to
kubelet (fsGroup), and ConfigMap files mount by subPath because the coordinator refuses
the symlinks of a ConfigMap directory.
*/}}
{{- define "hikyo.coordinator.podSpec" -}}
{{- $root := .root -}}
{{- $c := $root.Values.securityMaintenance.coordinator -}}
{{- $name := include "hikyo.coordinator.name" $root -}}
serviceAccountName: {{ $name }}
automountServiceAccountToken: true
restartPolicy: Never
securityContext:
  runAsNonRoot: true
  runAsUser: 65532
  runAsGroup: 65532
  fsGroup: 65532
  fsGroupChangePolicy: OnRootMismatch
  seccompProfile:
    type: RuntimeDefault
containers:
  - name: coordinator
    image: {{ include "hikyo.coordinator.image" $root | quote }}
    imagePullPolicy: IfNotPresent
    args:
      - security-maintenance
      {{- range .args }}
      - {{ . | quote }}
      {{- end }}
      - --config=/etc/hikyo/security-maintenance.json
    {{- with include "hikyo.releaseTrust.env" $root }}
    env:
      {{- . | nindent 6 }}
    {{- end }}
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop: ["ALL"]
      readOnlyRootFilesystem: true
    resources:
      {{- toYaml $c.resources | nindent 6 }}
    volumeMounts:
      {{- with include "hikyo.releaseTrust.volumeMounts" $root }}
      {{- . | nindent 6 }}
      {{- end }}
      - name: state
        mountPath: /var/lib/hikyo-security-maintenance
      - name: config
        mountPath: /etc/hikyo/security-maintenance.json
        subPath: security-maintenance.json
        readOnly: true
      - name: config
        mountPath: /etc/hikyo/security-feed-root.json
        subPath: security-feed-root.json
        readOnly: true
      - name: status
        mountPath: /run/hikyo-security-status
      - name: tmp
        mountPath: /tmp
volumes:
  {{- with include "hikyo.releaseTrust.volumes" $root }}
  {{- . | nindent 2 }}
  {{- end }}
  - name: state
    persistentVolumeClaim:
      claimName: {{ $name }}-state
  - name: config
    configMap:
      name: {{ $name }}
      defaultMode: 0444
  - name: status
    emptyDir:
      medium: Memory
      sizeLimit: 1Mi
  - name: tmp
    emptyDir: {}
{{- end -}}

{{/*
Release trust (DEC-14), rendered identically into the server and the coordinator, so the
two cannot run different postures. The render refuses what the binary would refuse at
start. Tolerates --reuse-values.
*/}}
{{- define "hikyo.releaseTrust.env" -}}
{{- $t := .Values.releaseTrust | default dict -}}
{{- with $t.mode }}
- name: HIKYO_RELEASE_TRUST
  value: {{ . | quote }}
{{- end }}
{{- if ($t.pqRoot | default dict).existingConfigMap }}
- name: HIKYO_PQ_ROOT_FILE
  value: /run/hikyo-pq-root/root.json
- name: HIKYO_PQ_ROOT_SHA256
  value: {{ $t.pqRoot.sha256 | quote }}
{{- end }}
{{- if $t.pqEvidenceExistingConfigMap }}
- name: HIKYO_PQ_EVIDENCE_DIR
  value: /run/hikyo-pq-evidence
{{- end }}
{{- with $t.approvedSHA256 }}
- name: HIKYO_RELEASE_APPROVED_SHA256
  value: {{ join "," . | quote }}
{{- end }}
{{- end -}}

{{- define "hikyo.releaseTrust.volumeMounts" -}}
{{- $t := .Values.releaseTrust | default dict -}}
{{- if ($t.pqRoot | default dict).existingConfigMap }}
- name: pq-root
  mountPath: /run/hikyo-pq-root
  readOnly: true
{{- end }}
{{- if $t.pqEvidenceExistingConfigMap }}
- name: pq-evidence
  mountPath: /run/hikyo-pq-evidence
  readOnly: true
{{- end }}
{{- end -}}

{{- define "hikyo.releaseTrust.volumes" -}}
{{- $t := .Values.releaseTrust | default dict -}}
{{- with ($t.pqRoot | default dict).existingConfigMap }}
- name: pq-root
  configMap:
    name: {{ . | quote }}
{{- end }}
{{- with $t.pqEvidenceExistingConfigMap }}
- name: pq-evidence
  configMap:
    name: {{ . | quote }}
    # A ConfigMap key cannot hold a slash, so items place each key in the verifier's tree.
    items: {{- toYaml $t.pqEvidenceItems | nindent 6 }}
{{- end }}
{{- end -}}

{{- define "hikyo.releaseTrust.validate" -}}
{{- $t := .Values.releaseTrust | default dict -}}
{{- $root := $t.pqRoot | default dict -}}
{{- $pinned := or $root.existingConfigMap $root.sha256 -}}
{{- if and $pinned (not (and $root.existingConfigMap $root.sha256)) -}}
  {{- fail "releaseTrust.pqRoot.existingConfigMap and releaseTrust.pqRoot.sha256 must be set together" -}}
{{- end -}}
{{- if and $pinned (eq (toString $t.mode) "compat") -}}
  {{- fail "releaseTrust.pqRoot pins a PQ root, which cannot run under releaseTrust.mode=compat" -}}
{{- end -}}
{{- if and $t.pqEvidenceExistingConfigMap (not $pinned) -}}
  {{- fail "releaseTrust.pqEvidenceExistingConfigMap needs a pinned releaseTrust.pqRoot" -}}
{{- end -}}
{{- $paths := list -}}
{{- range $t.pqEvidenceItems -}}{{- $paths = append $paths .path -}}{{- end -}}
{{- if $t.pqEvidenceExistingConfigMap -}}
  {{- if not (and (has "keyset.json" $paths) (has "keyset.sigset.json" $paths)) -}}
    {{- fail "releaseTrust.pqEvidenceItems must map the whole evidence tree, starting with keyset.json and keyset.sigset.json" -}}
  {{- end -}}
{{- else if $paths -}}
  {{- fail "releaseTrust.pqEvidenceItems needs releaseTrust.pqEvidenceExistingConfigMap" -}}
{{- end -}}
{{- if and $t.approvedSHA256 (not (or $pinned (eq (toString $t.mode) "strict"))) -}}
  {{- fail "releaseTrust.approvedSHA256 needs strict release trust: set releaseTrust.mode=strict or pin releaseTrust.pqRoot" -}}
{{- end -}}
{{- end -}}

{{- define "hikyo.server.validate" -}}
{{- include "hikyo.releaseTrust.validate" . -}}
{{- if include "hikyo.coordinator.enabled" . -}}
  {{- $coordinator := (.Values.securityMaintenance | default dict).coordinator | default dict -}}
  {{- if and (((.Values.networkPolicy | default dict).egress | default dict).restricted) (empty ((($coordinator.egress | default dict).apiServer | default dict).to)) -}}
    {{- fail "networkPolicy.egress.restricted requires securityMaintenance.coordinator.egress.apiServer.to: the coordinator cannot reach the Kubernetes API server otherwise" -}}
  {{- end -}}
{{- end -}}
{{- $storage := .Values.database.storageMonitoring -}}
{{- if $storage.enabled -}}
  {{- $url := required "database.storageMonitoring.kubeletURL is required" $storage.kubeletURL -}}
  {{- if not (regexMatch `^https://([a-z0-9]([a-z0-9.-]*[a-z0-9])?|\[[0-9a-f:]+\])(:[1-9][0-9]{0,4})?$` $url) -}}
    {{- fail "database.storageMonitoring.kubeletURL must be an HTTPS origin without credentials, path, query or fragment" -}}
  {{- end -}}
  {{- $port := regexFind `:[0-9]+$` $url -}}
  {{- if and $port (gt (atoi (trimPrefix ":" $port)) 65535) -}}
    {{- fail "database.storageMonitoring.kubeletURL port must be in 1..65535" -}}
  {{- end -}}
  {{- range $field := list "node" "pvc" -}}
    {{- $value := required (printf "database.storageMonitoring.%s is required" $field) (index $storage $field) -}}
    {{- if or (gt (len $value) 253) (not (regexMatch `^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$` $value)) -}}
      {{- fail (printf "database.storageMonitoring.%s must be a Kubernetes DNS subdomain name" $field) -}}
    {{- end -}}
  {{- end -}}
  {{- if and $storage.namespace (or (gt (len $storage.namespace) 63) (not (regexMatch `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$` $storage.namespace))) -}}
    {{- fail "database.storageMonitoring.namespace must be a Kubernetes namespace name" -}}
  {{- end -}}
{{- else if or $storage.kubeletURL $storage.node $storage.namespace $storage.pvc -}}
  {{- fail "database.storageMonitoring inputs require enabled=true" -}}
{{- end -}}
{{- $databaseSecret := required "database.existingSecret is required" .Values.database.existingSecret -}}
{{- $rootKeySecret := required "rootKey.existingSecret is required" .Values.rootKey.existingSecret -}}
{{- $upgradeStateClaim := required "upgrade.stateExistingClaim is required" .Values.upgrade.stateExistingClaim -}}
{{- if .Values.upgrade.unattended.enabled -}}
  {{- if or .Values.ha.enabled (ne (int .Values.replicaCount) 1) -}}
    {{- fail "upgrade.unattended requires ha.enabled=false and replicaCount=1" -}}
  {{- end -}}
  {{- if .Values.rollout.enabled -}}
    {{- fail "upgrade.unattended cannot share authority with rollout.enabled" -}}
  {{- end -}}
  {{- if or .Values.upgrade.existingClaim .Values.upgrade.evidence .Values.upgrade.targetManifestSHA256 .Values.upgrade.legacyWritersStopped -}}
    {{- fail "upgrade.unattended cannot combine manual bundle, evidence, target or legacy-writer overrides" -}}
  {{- end -}}
  {{- $scratchSecret := required "upgrade.unattended.scratchDatabaseExistingSecret is required" .Values.upgrade.unattended.scratchDatabaseExistingSecret -}}
  {{- $scratchKey := required "upgrade.unattended.scratchDatabaseKey is required" .Values.upgrade.unattended.scratchDatabaseKey -}}
  {{- if lt (int .Values.upgrade.unattended.startupFailureThreshold) 1 -}}
    {{- fail "upgrade.unattended.startupFailureThreshold must be positive" -}}
  {{- end -}}
  {{- if or (eq $scratchKey ".") (eq $scratchKey "..") (not (regexMatch "^[A-Za-z0-9._-]+$" $scratchKey)) -}}
    {{- fail "upgrade.unattended.scratchDatabaseKey must be one Secret key name" -}}
  {{- end -}}
{{- else -}}
{{- $upgradeClaim := required "upgrade.existingClaim is required" .Values.upgrade.existingClaim -}}
{{- if eq $upgradeClaim $upgradeStateClaim -}}
  {{- fail "upgrade public artifacts and writable installation state require separate claims" -}}
{{- end -}}
{{- end -}}
{{- if and .Values.upgrade.targetManifestSHA256 (not (regexMatch "^[0-9a-f]{64}$" .Values.upgrade.targetManifestSHA256)) -}}
  {{- fail "upgrade.targetManifestSHA256 must be an exact lowercase SHA-256" -}}
{{- end -}}
{{- if and .Values.upgrade.legacyWritersStopped (not .Values.upgrade.evidence) -}}
  {{- fail "upgrade.legacyWritersStopped requires public upgrade evidence" -}}
{{- end -}}
{{- $rootKeyName := required "rootKey.key is required" .Values.rootKey.key -}}
{{- if or (eq $rootKeyName ".") (eq $rootKeyName "..") (not (regexMatch "^[A-Za-z0-9._-]+$" $rootKeyName)) -}}
  {{- fail "rootKey.key must be one Secret key name using only letters, digits, dot, underscore, or hyphen" -}}
{{- end -}}
{{- $origin := required "externalOrigin is required" .Values.externalOrigin -}}
{{- if contains "\\" $origin -}}
  {{- fail "externalOrigin must not contain a backslash" -}}
{{- end -}}
{{- if not (regexMatch `^https?://[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*(:[1-9][0-9]{0,4})?$` $origin) -}}
  {{- fail "externalOrigin must be a canonical lowercase DNS origin without userinfo, path, query, fragment, trailing slash, or default port" -}}
{{- end -}}
{{- if and (not (hasPrefix "https://" $origin)) (not .Values.network.allowPlaintextOrigin) -}}
  {{- fail "externalOrigin must use https:// unless network.allowPlaintextOrigin is true" -}}
{{- end -}}
{{- if and .Values.mcp.enabled (not (hasPrefix "https://" $origin)) -}}
  {{- fail "mcp.enabled requires an https:// externalOrigin" -}}
{{- end -}}
{{- $portSuffix := regexFind `:[0-9]+$` $origin -}}
{{- if $portSuffix -}}
  {{- $port := atoi (trimPrefix ":" $portSuffix) -}}
  {{- if or (gt $port 65535) (and (hasPrefix "https://" $origin) (eq $port 443)) (and (hasPrefix "http://" $origin) (eq $port 80)) -}}
    {{- fail "externalOrigin port must be in 1..65535 and must omit the scheme default" -}}
  {{- end -}}
{{- end -}}
{{- if and (not .Values.mcp.enabled) (not (empty .Values.mcp.allowedOrigins)) -}}
  {{- fail "mcp.allowedOrigins requires mcp.enabled=true" -}}
{{- end -}}
{{- if and (not .Values.mcp.enabled) .Values.mcp.writeEnabled -}}
  {{- fail "mcp.writeEnabled requires mcp.enabled=true" -}}
{{- end -}}
{{- if ne (len .Values.mcp.allowedOrigins) (len (uniq .Values.mcp.allowedOrigins)) -}}
  {{- fail "mcp.allowedOrigins must not contain duplicates" -}}
{{- end -}}
{{- range $mcpOrigin := .Values.mcp.allowedOrigins -}}
  {{- if or (contains "\\" $mcpOrigin) (not (regexMatch `^https?://([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(:[1-9][0-9]{0,4})?$` $mcpOrigin)) -}}
    {{- fail (printf "mcp.allowedOrigins entry %q must be an exact canonical lowercase HTTP(S) origin" $mcpOrigin) -}}
  {{- end -}}
  {{- $mcpPortSuffix := regexFind `:[0-9]+$` $mcpOrigin -}}
  {{- if $mcpPortSuffix -}}
    {{- $mcpPort := atoi (trimPrefix ":" $mcpPortSuffix) -}}
    {{- if or (gt $mcpPort 65535) (and (hasPrefix "https://" $mcpOrigin) (eq $mcpPort 443)) (and (hasPrefix "http://" $mcpOrigin) (eq $mcpPort 80)) -}}
      {{- fail (printf "mcp.allowedOrigins entry %q port must be in 1..65535 and must omit the scheme default" $mcpOrigin) -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- if .Values.database.tls.existingSecret -}}
  {{- $databaseCAKey := required "database.tls.key is required when database.tls.existingSecret is set" .Values.database.tls.key -}}
  {{- if or (eq $databaseCAKey ".") (eq $databaseCAKey "..") (not (regexMatch "^[A-Za-z0-9._-]+$" $databaseCAKey)) -}}
    {{- fail "database.tls.key must be one Secret key name using only letters, digits, dot, underscore, or hyphen" -}}
  {{- end -}}
{{- end -}}
{{- $imageDigest := required "image.digest is required" .Values.image.digest -}}
{{- if .Values.ha.enabled -}}
  {{- if and (lt (int .Values.ha.replicaCount) 2) (not (and .Values.rollout.enabled .Values.rollout.topologyNodeIDs (eq (int .Values.ha.replicaCount) 1))) -}}
    {{- fail "ha.replicaCount must be at least 2 when ha.enabled: multi-node HA needs more than one replica" -}}
  {{- end -}}
  {{- if gt (int .Values.ha.minAvailable) (int .Values.ha.replicaCount) -}}
    {{- fail "ha.minAvailable must not exceed ha.replicaCount, or the PodDisruptionBudget blocks every voluntary disruption" -}}
  {{- end -}}
{{- end -}}
{{- end -}}

{{/*
hikyo.server.enabled is false only for an explicit server.enabled=false: values
kept by --reuse-values from a chart without the key still install the server.
*/}}
{{- define "hikyo.server.enabled" -}}
{{- if ne (toString (.Values.server | default dict).enabled) "false" -}}true{{- end -}}
{{- end -}}

{{/* An operator-only installation refuses what only a server would honour. */}}
{{- define "hikyo.topology.validate" -}}
{{- if not (include "hikyo.server.enabled" .) -}}
  {{- if not (.Values.operator | default dict).enabled -}}
    {{- fail "server.enabled=false needs operator.enabled=true: there is nothing else to install" -}}
  {{- end -}}
  {{- $policy := .Values.networkPolicy | default dict -}}
  {{- $trust := .Values.releaseTrust | default dict -}}
  {{- $settings := dict
      "ha.enabled" (.Values.ha | default dict).enabled
      "rollout.enabled" (.Values.rollout | default dict).enabled
      "mcp.enabled" (.Values.mcp | default dict).enabled
      "upgrade.unattended.enabled" ((.Values.upgrade | default dict).unattended | default dict).enabled
      "database.storageMonitoring.enabled" ((.Values.database | default dict).storageMonitoring | default dict).enabled
      "networkPolicy.ingress.restricted" ($policy.ingress | default dict).restricted
      "networkPolicy.egress.restricted" ($policy.egress | default dict).restricted
      "releaseTrust.mode" $trust.mode
      "releaseTrust.approvedSHA256" $trust.approvedSHA256
      "releaseTrust.pqRoot.sha256" ($trust.pqRoot | default dict).sha256
      "releaseTrust.pqRoot.existingConfigMap" ($trust.pqRoot | default dict).existingConfigMap
      "releaseTrust.pqEvidenceExistingConfigMap" $trust.pqEvidenceExistingConfigMap
      "mcp.writeEnabled" (.Values.mcp | default dict).writeEnabled
      "rollout.enrolled" (.Values.rollout | default dict).enrolled
      "tls.existingSecret" (.Values.tls | default dict).existingSecret -}}
  {{- range $name, $value := $settings -}}
    {{- if $value -}}
      {{- fail (printf "%s configures the server, which server.enabled=false does not install" $name) -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- end -}}

{{- define "hikyo.operator.validate" -}}
{{- if not (hasKey .Values "operator") -}}
  {{- fail "operator values are required" -}}
{{- end -}}
{{- if not (hasKey .Values.operator "enabled") -}}
  {{- fail "operator.enabled is required" -}}
{{- end -}}
{{- if .Values.operator.enabled -}}
  {{- if not (hasKey .Values.operator "namespaces") -}}
    {{- fail "operator.namespaces is required; use [] explicitly for cluster-wide authority" -}}
  {{- end -}}
  {{- if not (kindIs "slice" .Values.operator.namespaces) -}}
    {{- fail "operator.namespaces must be a list" -}}
  {{- end -}}
  {{- if ne (len .Values.operator.namespaces) (len (uniq .Values.operator.namespaces)) -}}
    {{- fail "operator.namespaces must not contain duplicates" -}}
  {{- end -}}
  {{- range .Values.operator.namespaces -}}
    {{- if empty . -}}
      {{- fail "operator.namespaces entries must not be empty" -}}
    {{- end -}}
  {{- end -}}
  {{- if not (hasKey .Values.operator "triggerRollouts") -}}
    {{- fail "operator.triggerRollouts is required" -}}
  {{- end -}}
  {{- if not (hasKey .Values.operator "statusReporting") -}}
    {{- fail "operator.statusReporting is required" -}}
  {{- end -}}
  {{- if not (kindIs "bool" .Values.operator.statusReporting) -}}
    {{- fail "operator.statusReporting must be a boolean" -}}
  {{- end -}}
  {{- if not (hasKey .Values.operator "designatedServiceAccounts") -}}
    {{- fail "operator.designatedServiceAccounts is required" -}}
  {{- end -}}
  {{- if not (kindIs "map" .Values.operator.designatedServiceAccounts) -}}
    {{- fail "operator.designatedServiceAccounts must be a map" -}}
  {{- end -}}
  {{- range $namespace, $serviceAccounts := .Values.operator.designatedServiceAccounts -}}
    {{- if not (kindIs "slice" $serviceAccounts) -}}
      {{- fail (printf "operator.designatedServiceAccounts[%s] must be a list" $namespace) -}}
    {{- end -}}
    {{- range $serviceAccounts -}}
      {{- if empty . -}}
        {{- fail (printf "operator.designatedServiceAccounts[%s] entries must not be empty" $namespace) -}}
      {{- end -}}
    {{- end -}}
    {{- if not (empty $.Values.operator.namespaces) -}}
      {{- if not (has $namespace $.Values.operator.namespaces) -}}
        {{- fail (printf "operator.designatedServiceAccounts[%s]: namespace %q is not in operator.namespaces; a TokenRequest grant for an unwatched namespace grants nothing" $namespace $namespace) -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
  {{- $resources := required "operator.resources is required" .Values.operator.resources -}}
  {{- $requests := required "operator.resources.requests is required" .Values.operator.resources.requests -}}
  {{- $limits := required "operator.resources.limits is required" .Values.operator.resources.limits -}}
  {{- $requestCPU := required "operator.resources.requests.cpu is required" .Values.operator.resources.requests.cpu -}}
  {{- $requestMemory := required "operator.resources.requests.memory is required" .Values.operator.resources.requests.memory -}}
  {{- $limitCPU := required "operator.resources.limits.cpu is required" .Values.operator.resources.limits.cpu -}}
  {{- $limitMemory := required "operator.resources.limits.memory is required" .Values.operator.resources.limits.memory -}}
  {{- $replicaCount := required "operator.replicaCount is required" .Values.operator.replicaCount -}}
  {{- if not (hasKey .Values.operator "leaderElection") -}}
    {{- fail "operator.leaderElection is required" -}}
  {{- end -}}
  {{- if not .Values.operator.leaderElection -}}
    {{- fail "operator.leaderElection must be true" -}}
  {{- end -}}
{{- end -}}
{{- end -}}

{{/*
hikyo.operator.clusterReads is the cluster-scoped read rule set of the operator
ClusterRole in both authority modes. Status reporting adds `get` on exactly the
kube-system Namespace, whose UID is the reported cluster id.
*/}}
{{- define "hikyo.operator.clusterReads" -}}
- apiGroups: ["hikyo.dev"]
  resources: ["hikyoinstances"]
  verbs: ["get", "list", "watch"]
- apiGroups: ["apiextensions.k8s.io"]
  resources: ["customresourcedefinitions"]
  resourceNames: ["hikyoinstances.hikyo.dev", "hikyosecrets.hikyo.dev"]
  verbs: ["get"]
{{- if .Values.operator.statusReporting }}
- apiGroups: [""]
  resources: ["namespaces"]
  resourceNames: ["kube-system"]
  verbs: ["get"]
{{- end }}
{{- end -}}

{{/*
hikyo.operator.namespaceRules is the per-namespace access rule set, rendered
into the cluster-wide ClusterRole OR into each watched namespace's Role so both
modes grant IDENTICAL namespace-scoped authority. It deliberately carries NO
serviceaccounts/token rule — TokenRequest grants are per-namespace Roles in both
modes (ADR § Identity: mandatory per-namespace, resourceNames-restricted).
*/}}
{{- define "hikyo.operator.namespaceRules" -}}
- apiGroups: ["hikyo.dev"]
  resources: ["hikyosecrets"]
  # `patch` is used ONLY for JSON-merge finalizer bookkeeping (a merge patch on
  # metadata.finalizers), never a whole-object update.
  verbs: ["get", "list", "watch", "patch"]
- apiGroups: ["hikyo.dev"]
  resources: ["hikyosecrets/status"]
  verbs: ["update", "patch"]
# finalizers/update is required when the OwnerReferencesPermissionEnforcement
# admission plugin is enabled, because controller ownerRefs carry
# blockOwnerDeletion.
- apiGroups: ["hikyo.dev"]
  resources: ["hikyosecrets/finalizers"]
  verbs: ["update"]
- apiGroups: [""]
  resources: ["events"]
  verbs: ["create", "patch"]
# Secrets: get/create/update/patch; no list/watch. Opt-in delete withdraws
# owned typed Secrets under authoritative refusal, using UID/version preconditions.
# The operator reads
# every Secret through the uncached API reader (no Secret informer), so
# list/watch would only cache Secret values and enlarge the compromise blast
# radius.
- apiGroups: [""]
  resources: ["secrets"]
  verbs: ["get", "create", "update", "patch"{{ if .Values.operator.nativeSecretTypes }}, "delete"{{ end }}]
{{- if .Values.operator.triggerRollouts }}
- apiGroups: ["apps"]
  resources: ["deployments", "statefulsets", "daemonsets"]
  verbs: ["get", "list", "watch", "patch"]
{{- end }}
- apiGroups: [""]
  resources: ["serviceaccounts"]
  verbs: ["get"]
{{- end -}}
