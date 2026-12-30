#!/bin/sh
# Choose a process once per Pod. Only the upgrade Job changes the CRDs.
set -eu
export PATH="$PATH:/ko-app:/app"
k() { "${KUBECTL:-kubectl}" "$@"; }

ready() {
  groups=$(k get crd appgroups.w7panel.com --ignore-not-found -o json) || return 2
  current=$(printf '%s\n' "${groups:-null}" | jq -r --argjson requireNetworkStatus true -f "$(dirname "$0")/appgroup-layout-ready.jq") || return 2
  if [ "$current" != true ]; then return 1; fi
  workloads=$(k get crd workloads.w7panel.com --ignore-not-found -o jsonpath='{.spec.scope}') || return 2
  if [ "$workloads" != Cluster ]; then return 1; fi
  phase=$(k get configmap w7panel-group-scope-v1 -n kube-system --ignore-not-found -o jsonpath='{.data.phase}') || return 2
  case "$phase" in
    ''|complete) return 0 ;;
  esac
  return 1
}

if [ "${1:-}" = --ready ]; then ready; exit $?; fi

start_if_ready() {
  if ready; then exec w7panel "$@"; else
    result=$?
    [ "$result" -eq 1 ] || exit "$result"
  fi
}

start_if_ready "$@"
# Publish the role before rechecking, so a concurrent handover cannot miss us.
k label pod "$METADATA_NAME" -n "$HELM_NAMESPACE" w7panel.com/group-transition=true --overwrite
start_if_ready "$@"
if [ "${K8S_WATCH:-false}" != true ]; then export WEBHOOK_ENABLED=false; fi
export APP_WATCH=false K8S_WATCH=false
exec w7panel server:group-transition
