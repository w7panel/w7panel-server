# Shared by the scope and task migrations. Callers provide tmp, k and fail.
lock_name=w7panel-group-scope-v1
read_state() {
  k get configmap "$lock_name" -n kube-system --ignore-not-found -o json > "$tmp/state"
  if [ ! -s "$tmp/state" ]; then
    printf '{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"%s","namespace":"kube-system"},"data":{}}' "$lock_name" > "$tmp/state"
  fi
  phase=$(jq -r '.data.phase // "prepare"' "$tmp/state")
}
# Every state transition is conditional on the last resourceVersion. A stale
# worker cannot release a lock held by a replacement upgrade Pod.
write_state() {
  jq "$@" "$tmp/state" > "$tmp/next" || return 1
  action=create
  if jq -e '.metadata.resourceVersion' "$tmp/state" >/dev/null; then action=replace; fi
  k "$action" -n kube-system -f "$tmp/next" -o json > "$tmp/saved" || return 1
  mv "$tmp/saved" "$tmp/state" || return 1
  phase=$(jq -er '.data.phase' "$tmp/state")
}
# A rollout can be reported ready while the previous ReplicaSet has terminating
# Pods. Verify the actual Pod set too. Legacy agent init containers run before
# their panel process and have no Deployment.
wait_controllers() {
  if [ -z "${DEPLOYMENT_NAME:-}" ]; then
    jq -e '.spec.initContainers[]? | select(.name=="w7panel-agent-init")' "$tmp/pod" >/dev/null || fail "missing panel Deployment"
    return
  fi
  k rollout status "deployment/$DEPLOYMENT_NAME" -n "$ns" --timeout=300s
  attempts=0
  while [ "$attempts" -lt 150 ]; do
    k get pods -n "$ns" -l "app=$DEPLOYMENT_NAME" -o json > "$tmp/controllers"
    if jq -e '[.items[] | select(.status.phase!="Succeeded" and .status.phase!="Failed")] |
      length>0 and all(.[]; .metadata.labels["w7panel.com/group-transition"]=="true" and .metadata.deletionTimestamp==null and any(.status.conditions[]?; .type=="Ready" and .status=="True"))' "$tmp/controllers" >/dev/null; then return; fi
    attempts=$((attempts+1))
    sleep 2
  done
  fail "old panel Pods have not exited"
}

ns=${GROUP_MIGRATION_NAMESPACE:-${NAMESPACE:-default}}
acquire_lock() {
  pod=${GROUP_MIGRATION_POD:-${HOSTNAME:-}}
  [ -n "$pod" ] || fail "missing upgrade Pod identity"
  k get pod "$pod" -n "$ns" -o json > "$tmp/pod"
  uid=$(jq -er '.metadata.uid' "$tmp/pod")
  user=$(jq -er '"system:serviceaccount:"+.metadata.namespace+":"+(.spec.serviceAccountName // "default")' "$tmp/pod")
  if jq -e '.data.owner' "$tmp/state" >/dev/null; then
    previous=$(jq -er '.data.owner' "$tmp/state")
    if [ "$previous" != "$uid" ]; then
      k get pod "$(jq -er .data.pod "$tmp/state")" -n "$(jq -er .data.ns "$tmp/state")" --ignore-not-found -o json > "$tmp/owner"
      if [ -s "$tmp/owner" ] && jq -e --arg uid "$previous" '.metadata.uid==$uid and .status.phase!="Failed" and .status.phase!="Succeeded"' "$tmp/owner" >/dev/null; then
        fail "another upgrade Pod is still running"
      fi
    fi
  fi
  write_state --arg uid "$uid" --arg ns "$ns" --arg pod "$pod" --arg user "$user" --arg phase "$phase" '
   .data += {owner:$uid,ns:$ns,pod:$pod,user:$user,phase:$phase}'
}

release_lock() {
  write_state --arg phase "$1" '.data.phase=$phase | del(.data.owner,.data.ns,.data.pod,.data.user)'
}
