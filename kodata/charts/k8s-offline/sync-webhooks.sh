#!/bin/bash
set -euo pipefail

release=$WEBHOOK_RELEASE
namespace=$WEBHOOK_NAMESPACE
fullname=$WEBHOOK_FULLNAME
legacy="$fullname-agent-oversold.$namespace"
oversold="$fullname-oversold"
resource=mutatingwebhookconfigurations
config_dir=${WEBHOOK_CONFIG_DIR:-/webhooks}
names=("$fullname-webhook" "$fullname-crd-webhook" "$fullname-webhook-jobs" "$oversold" "$legacy")
work=$(mktemp -d)
changed=()

kube() { kubectl --request-timeout=8s "$@"; }
get() { kube get "$resource" "$1" --ignore-not-found -o json; }

owned() {
    jq -e --arg release "$release" --arg ns "$namespace" '
        .metadata.annotations["meta.helm.sh/release-name"] == $release and
        .metadata.annotations["meta.helm.sh/release-namespace"] == $ns' "$1" >/dev/null
}

can_adopt_panel() {
    jq -e --arg full "$fullname" --arg ns "$namespace" '
        (.metadata.annotations["meta.helm.sh/release-name"] // "") == "" and
        (.metadata.annotations["meta.helm.sh/release-namespace"] // "") == "" and
        (.metadata.labels["app.kubernetes.io/managed-by"] // "") == "" and
        (.webhooks | length) == 1 and
        (.webhooks[0] | .name == ($full + "." + $ns + ".svc") and
         (.clientConfig.service | .namespace == $ns and .path == "/mutate" and
          ((.name == $full and (.port // 443) == 9443) or
           (.name == ($full + "-agent-webhook") and .port == 9444))))' "$1" >/dev/null
}

write() {
    local name=$1 desired=$2 current
    current=$(get "$name") || return
    if [[ -z $current ]]; then
        kube create -f "$desired"
        return
    fi
    printf '%s' "$current" > "$work/current"
    if ! owned "$work/current"; then
        if [[ $name == "$legacy" || $name == "$oversold" ]] || ! can_adopt_panel "$work/current"; then
            echo "Webhook $name changed ownership during reconciliation" >&2
            return 1
        fi
    fi
    printf '%s' "$current" | jq --slurpfile desired "$desired" '
        .metadata.labels += $desired[0].metadata.labels |
        .metadata.annotations += $desired[0].metadata.annotations |
        if $desired[0].metadata.annotations["cert-manager.io/inject-ca-from"] == null
        then del(.metadata.annotations["cert-manager.io/inject-ca-from"]) else . end |
        .webhooks = $desired[0].webhooks' | kube replace -f -
}

remove() {
    local name=$1 adopt_panel=${2:-false}
    get "$name" > "$work/current" || return
    [[ -s "$work/current" ]] || return 0
    if ! owned "$work/current"; then
        if [[ $adopt_panel != true ]] || ! can_adopt_panel "$work/current"; then
            echo "Skipping webhook $name because it does not belong to this release" >&2
            return 0
        fi
    fi
    jq '{apiVersion:"v1", kind:"DeleteOptions", preconditions: {uid:.metadata.uid, resourceVersion:.metadata.resourceVersion}}' "$work/current" |
        kube delete --raw "/apis/admissionregistration.k8s.io/v1/$resource/$name" -f -
}

restore() {
    local name=$1 backup="$work/$1.before" current
    current=$(get "$name") || return
    if [[ -z $current ]]; then
        if [[ -s $backup ]]; then
            jq 'del(.metadata.uid, .metadata.resourceVersion, .metadata.creationTimestamp, .metadata.generation, .metadata.managedFields)' "$backup" | kube create -f -
        fi
        return
    fi
    printf '%s' "$current" > "$work/current"
    if ! owned "$work/current"; then
        if [[ -s $backup ]] && jq -e --slurpfile backup "$backup" '
            def comparable: del(.metadata.resourceVersion, .metadata.generation, .metadata.managedFields);
            comparable == ($backup[0] | comparable)' "$work/current" >/dev/null; then
            return 0
        fi
        echo "Cannot restore $name because its current owner could not be verified" >&2
        return 1
    fi
    if [[ -s $backup ]]; then
        jq --slurpfile current "$work/current" '
            .metadata.resourceVersion = $current[0].metadata.resourceVersion |
            .metadata.uid = $current[0].metadata.uid |
            del(.metadata.managedFields)' "$backup" | kube replace -f -
    else
        remove "$name"
    fi
}

park() {
    jq '.webhooks[0].matchConditions |= ((. // []) |
        map(select(.name != "webhook-name-migration")) +
        [{"name":"webhook-name-migration","expression":"false"}])' "$1"
}

cleanup() {
    local status=$? name index
    trap - EXIT
    if (( status != 0 )); then
        set +e
        # Stop the new registration before restoring the old one.
        if [[ -s "$work/$legacy.before" && -f "$work/new-oversold-parked" ]]; then
            write "$oversold" "$work/new-oversold-parked"
        fi
        for (( index=${#changed[@]}-1; index>=0; index-- )); do
            name=${changed[index]}
            restore "$name" || echo "Failed to restore webhook configuration $name" >&2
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
    for name in "${names[@]}"; do
        remove "$name"
    done
    exit 0
fi

for name in "${names[@]}"; do
    get "$name" > "$work/$name.before"
    if [[ -s "$work/$name.before" ]] && ! owned "$work/$name.before"; then
        case $name in
            "$oversold"|"$legacy") echo "Webhook $name belongs to another release" >&2; exit 1 ;;
            *) can_adopt_panel "$work/$name.before" || { echo "Cannot adopt webhook $name" >&2; exit 1; } ;;
        esac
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

# Verify every destination before changing any live registration.
jq -c '.[]' "$config_dir/webhook-configurations.json" > "$work/entries"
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

for name in "${names[@]:0:3}"; do
    if [[ -s "$work/$name.desired" ]]; then
        changed+=("$name")
        write "$name" "$work/$name.desired"
    fi
done

if [[ -s "$work/$oversold.desired" ]]; then
    changed+=("$oversold")
    if [[ -s "$work/$legacy.before" ]]; then
        park "$work/$oversold.desired" > "$work/new-oversold-parked"
        write "$oversold" "$work/new-oversold-parked"
        park "$work/$legacy.before" > "$work/legacy-parked"
        changed+=("$legacy")
        write "$legacy" "$work/legacy-parked"
    fi
    write "$oversold" "$work/$oversold.desired"
    get "$oversold" | jq -e '
        (.webhooks[0].clientConfig.caBundle | length) > 0 and
        all(.webhooks[0].matchConditions[]?; .name != "webhook-name-migration")' >/dev/null
fi

for name in "${names[@]}"; do
    if [[ ! -s "$work/$name.desired" && -s "$work/$name.before" ]]; then
        if [[ $name != "$legacy" || ! -f "$work/legacy-parked" ]]; then
            changed+=("$name")
        fi
        remove "$name" true
    fi
done
