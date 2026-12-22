#!/bin/bash
set -euo pipefail

release=$WEBHOOK_RELEASE
namespace=$WEBHOOK_NAMESPACE
fullname=$WEBHOOK_FULLNAME
legacy="$fullname-agent-oversold.$namespace"
oversold="$fullname-oversold"
resource=mutatingwebhookconfigurations
config_dir=${WEBHOOK_CONFIG_DIR:-/webhooks}
legacy_names=("$fullname-webhook" "$fullname-crd-webhook" "$fullname-webhook-jobs")
if [[ $WEBHOOK_CHILD_PANEL == true ]]; then
    legacy_names+=("$fullname-agent-webhook" "$fullname-agent-crd-webhook")
else
    legacy_names+=("$legacy")
fi
work=$(mktemp -d)
changed=()

kube() { kubectl --request-timeout=8s "$@"; }
get() { kube get "$resource" "$1" --ignore-not-found -o json; }

owned() {
    [[ -s $1 ]] || return 1
    jq -e --arg release "$release" --arg ns "$namespace" '
        .metadata.annotations["meta.helm.sh/release-name"] == $release and
        .metadata.annotations["meta.helm.sh/release-namespace"] == $ns' "$1" >/dev/null
}

can_retire() {
    local name=$1 file=$2
    if owned "$file"; then
        return 0
    fi
    local service=$fullname
    if [[ $name == "$legacy" ]]; then
        return 1
    fi
    if [[ $name == "$fullname-agent-webhook" || $name == "$fullname-agent-crd-webhook" ]]; then
        service="$fullname-agent"
    fi
    jq -e --arg full "$service" --arg ns "$namespace" '
        (.metadata.annotations["meta.helm.sh/release-name"] // "") == "" and
        (.metadata.annotations["meta.helm.sh/release-namespace"] // "") == "" and
        (.metadata.labels["app.kubernetes.io/managed-by"] // "") == "" and
        (.webhooks | length) == 1 and
        (.webhooks[0] | .name == ($full + "." + $ns + ".svc") and
         (.clientConfig.service | .namespace == $ns and .path == "/mutate" and
          ((.name == $full and (.port // 443) == 9443) or
           (.name == ($full + "-agent-webhook") and .port == 9444))))' "$file" >/dev/null
}

write() {
    local name=$1 desired=$2
    get "$name" > "$work/current" || return
    if ! owned "$work/current" ||
        ! jq -e --slurpfile before "$work/$name.before" '.metadata.uid == $before[0].metadata.uid' "$work/current" >/dev/null; then
        echo "Webhook $name is missing or changed ownership or identity" >&2
        return 1
    fi
    jq --slurpfile desired "$desired" '
        if $desired[0].metadata.annotations["cert-manager.io/inject-ca-from"] == null
        then del(.metadata.annotations["cert-manager.io/inject-ca-from"])
        else .metadata.annotations["cert-manager.io/inject-ca-from"] = $desired[0].metadata.annotations["cert-manager.io/inject-ca-from"] end |
        .webhooks[0].clientConfig = $desired[0].webhooks[0].clientConfig |
        if $desired[0].webhooks[0].matchConditions == null
        then del(.webhooks[0].matchConditions)
        else .webhooks[0].matchConditions = $desired[0].webhooks[0].matchConditions end' "$work/current" | kube replace -f -
}

remove_legacy() {
    local name=$1
    get "$name" > "$work/current" || return
    [[ -s "$work/current" ]] || return 0
    if ! can_retire "$name" "$work/current"; then
        echo "Cannot verify legacy webhook $name belongs to this release" >&2
        return 1
    fi
    jq '{apiVersion:"v1", kind:"DeleteOptions", preconditions: {uid:.metadata.uid, resourceVersion:.metadata.resourceVersion}}' "$work/current" |
        kube delete --raw "/apis/admissionregistration.k8s.io/v1/$resource/$name" -f -
}

park() {
    jq '.webhooks[0].matchConditions |= ((. // []) |
        map(select(.name != "webhook-name-migration")) +
        [{"name":"webhook-name-migration","expression":"false"}])' "$1"
}

cleanup() {
    local status=$? name index restore_legacy=true
    trap - EXIT
    if (( status != 0 )) && [[ ! -f "$work/activated" ]]; then
        set +e
        # Keep just one oversold registration active while restoring the old target.
        if [[ -f "$work/legacy-parked" ]] && ! write "$oversold" "$work/new-oversold-parked"; then
            restore_legacy=false
            echo "Could not pause $oversold before restoring $legacy" >&2
        fi
        for (( index=${#changed[@]}-1; index>=0; index-- )); do
            name=${changed[index]}
            if [[ $restore_legacy == false && ( $name == "$legacy" || $name == "$oversold" ) ]]; then
                continue
            fi
            write "$name" "$work/$name.before" || echo "Failed to restore webhook configuration $name" >&2
        done
    fi
    rm -rf -- "$work"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 143' TERM

account=/var/run/secrets/kubernetes.io/serviceaccount
if [[ -r "$account/token" ]]; then
    export KUBECONFIG="$work/kubeconfig"
    host=$KUBERNETES_SERVICE_HOST
    if [[ $host == *:* ]]; then host="[$host]"; fi
    cat > "$KUBECONFIG" <<CONFIG
apiVersion: v1
kind: Config
clusters:
- name: cluster
  cluster:
    server: https://$host:$KUBERNETES_SERVICE_PORT
    certificate-authority: $account/ca.crt
users:
- name: webhook-sync
  user:
    tokenFile: $account/token
contexts:
- name: webhook-sync
  context:
    cluster: cluster
    user: webhook-sync
    namespace: $namespace
current-context: webhook-sync
CONFIG
fi

if [[ $1 == delete ]]; then
    for name in "${legacy_names[@]}"; do
        remove_legacy "$name"
    done
    exit 0
fi

# Helm manages the new registrations. Validate ownership before changing either generation.
jq -c '.[]' "$config_dir/webhook-configurations.json" > "$work/entries"
while IFS= read -r entry; do
    name=$(jq -r '.manifest.metadata.name' <<<"$entry")
    get "$name" > "$work/$name.before"
    if ! owned "$work/$name.before"; then
        echo "Helm registration $name is missing or belongs to another release" >&2
        exit 1
    fi
done < "$work/entries"
for name in "${legacy_names[@]}"; do
    get "$name" > "$work/$name.before"
    if [[ -s "$work/$name.before" ]] && ! can_retire "$name" "$work/$name.before"; then
        echo "Cannot verify legacy webhook $name belongs to this release" >&2
        exit 1
    fi
done

if jq -e --arg oversold "$oversold" 'any(.[]; .manifest.metadata.name == $oversold)' "$config_dir/webhook-configurations.json" >/dev/null; then
    kube get "$resource" -o json | jq -e --arg name "$oversold" --arg legacy "$legacy" '
        all(.items[] | select(.metadata.name != $name and .metadata.name != $legacy) | .webhooks[];
            .name != "oversold.w7panel.w7.com" or any(.matchConditions[]?; .expression == "false"))' >/dev/null ||
        { echo "Another oversold webhook is still active" >&2; exit 1; }
fi

wait_for_rollout() {
    local kind=$1 name=$2
    while (( SECONDS < readiness_deadline )); do
        if kube -n "$namespace" get "$kind" "$name" -o json | jq -e '
            .status.observedGeneration >= .metadata.generation and
            if .kind == "DaemonSet" then
                .status.desiredNumberScheduled > 0 and
                .status.updatedNumberScheduled == .status.desiredNumberScheduled and
                .status.numberAvailable == .status.desiredNumberScheduled
            else
                (.status.updatedReplicas // 0) == .spec.replicas and
                (.status.replicas // 0) == .spec.replicas and
                (.status.availableReplicas // 0) == .spec.replicas
            end' >/dev/null; then
            return
        fi
        sleep 2
    done
    echo "Webhook rollout did not finish for $kind/$name" >&2
    return 1
}

prepare() {
    local entry=$1 name service port secret ca
    name=$(jq -r '.manifest.metadata.name' <<<"$entry")
    service=$(jq -r '.manifest.webhooks[0].clientConfig.service.name' <<<"$entry")
    port=$(jq -r '.manifest.webhooks[0].clientConfig.service.port' <<<"$entry")
    secret=$(jq -r '.secret' <<<"$entry")
    if [[ ! -s "$work/$service.ca" ]]; then
        local deadline=$readiness_deadline
        while (( SECONDS < deadline )); do
            ca=$(kube -n "$namespace" get secret "$secret" --ignore-not-found -o json |
                jq -r '.data["ca.crt"] // .data["tls.crt"] // empty') || return
            if [[ -n $ca ]] && printf '%s' "$ca" | base64 -d > "$work/probe.ca" &&
                [[ $(curl --fail --silent --max-time 4 --noproxy '*' --cacert "$work/probe.ca" \
                    --output /dev/null --write-out '%{http_code}' "https://$service.$namespace.svc:$port/readyz") == 200 ]]; then
                mv "$work/probe.ca" "$work/$service.ca"
                break
            fi
            sleep 2
        done
        if [[ ! -s "$work/$service.ca" ]]; then
            echo "Webhook TLS readiness failed for $service.$namespace.svc:$port" >&2
            return 1
        fi
    fi
    ca=$(base64 -w 0 "$work/$service.ca")
    jq --arg ca "$ca" '.manifest | .webhooks[0].clientConfig.caBundle = $ca' <<<"$entry" > "$work/$name.desired"
}

# Verify every destination before enabling a new registration.
readiness_deadline=$((SECONDS + 150))
if [[ -s "$work/entries" ]]; then
    wait_for_rollout deployment "$fullname"
    if [[ $WEBHOOK_AGENT_ENABLED == true ]]; then
        wait_for_rollout daemonset "$fullname-agent"
    fi
fi
while IFS= read -r entry; do
    prepare "$entry"
done < "$work/entries"

# Panel registrations overlap until all three new rules can admit requests.
while IFS= read -r entry; do
    name=$(jq -r '.manifest.metadata.name' <<<"$entry")
    if [[ $name == "$oversold" ]]; then
        continue
    fi
    changed+=("$name")
    write "$name" "$work/$name.desired"
done < "$work/entries"

if [[ -s "$work/$oversold.desired" ]]; then
    if [[ -s "$work/$legacy.before" ]] &&
        jq -e 'all(.webhooks[0].matchConditions[]?; .expression != "false")' "$work/$legacy.before" >/dev/null; then
        park "$work/$oversold.desired" > "$work/new-oversold-parked"
        changed+=("$oversold")
        write "$oversold" "$work/new-oversold-parked"
        park "$work/$legacy.before" > "$work/legacy-parked"
        changed+=("$legacy")
        write "$legacy" "$work/legacy-parked"
    else
        changed+=("$oversold")
    fi
    write "$oversold" "$work/$oversold.desired"
fi

while IFS= read -r entry; do
    name=$(jq -r '.manifest.metadata.name' <<<"$entry")
    get "$name" | jq -es --slurpfile desired "$work/$name.desired" '
        length == 1 and
        (.[0].webhooks[0].clientConfig | .service == $desired[0].webhooks[0].clientConfig.service and (.caBundle | length) > 0) and
        all(.[0].webhooks[0].matchConditions[]?; .expression != "false")' >/dev/null
done < "$work/entries"

# Cleanup may be retried without disabling working replacement registrations.
touch "$work/activated"
for name in "${legacy_names[@]}"; do
    remove_legacy "$name"
done
