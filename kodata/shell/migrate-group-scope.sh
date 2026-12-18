#!/bin/sh
# Called by both upgrade Jobs. Never trace these commands: the snapshot may
# include private application configuration and Pod templates.
set +x
set -eu
umask 077
transition=${1:-}
state=w7panel-group-scope-v1
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# Keep discovery local to this Job. kubectl caches the namespaced REST path
# even after the CRD has been re-created under the same group and version.
cache="$tmp/discovery"
k() { "${KUBECTL:-kubectl}" "$@" --cache-dir="$cache"; }
fail() { echo "group scope: $*" >&2; exit 1; }
scope() {
  k get crd "$1.w7panel.com" --ignore-not-found -o jsonpath='{.spec.scope}'
}
read_state() {
  k get configmap "$state" -n kube-system --ignore-not-found -o json > "$tmp/state"
  if [ ! -s "$tmp/state" ]; then
    printf '{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"%s","namespace":"kube-system"},"data":{}}' "$state" > "$tmp/state"
  fi
  phase=$(jq -r '.data.phase // "prepare"' "$tmp/state")
}
# Every state transition is conditional on the last resourceVersion. A stale
# worker cannot release a lock held by a replacement upgrade Pod.
write_state() {
  jq "$@" "$tmp/state" > "$tmp/next"
  action=create
  if jq -e '.metadata.resourceVersion' "$tmp/state" >/dev/null; then action=replace; fi
  k "$action" -n kube-system -f "$tmp/next" -o json > "$tmp/saved"
  mv "$tmp/saved" "$tmp/state"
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
read_state
ag=$(scope appgroups)
wl=$(scope workloads)
case "$phase" in
  complete|prepare|rolledback)
    if [ "$ag" != Namespaced ] && [ "$wl" != Namespaced ] && ! jq -e '.data.owner' "$tmp/state" >/dev/null; then
      # Existing cluster-scoped groups can still require a field migration.
      if [ "$ag" = Cluster ] && [ -s "$transition" ] && [ -n "${DEPLOYMENT_NAME:-}" ]; then
        wait_controllers
      fi
      exit 0
    fi ;;
  restore|rollback) ;;
  *) fail "unknown checkpoint $phase" ;;
esac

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
case "$phase" in complete|rolledback) phase=prepare ;; esac
write_state --arg uid "$uid" --arg ns "$ns" --arg pod "$pod" --arg user "$user" --arg phase "$phase" '
 .data += {owner:$uid,ns:$ns,pod:$pod,user:$user,phase:$phase}'

release_lock() {
  write_state --arg phase "$1" '.data.phase=$phase | del(.data.owner,.data.ns,.data.pod,.data.user)'
}

snapshot() {
  printf '{}' > "$tmp/backup"
  for resource in appgroups workloads; do
    existing=$(scope "$resource")
    [ "$existing" = Namespaced ] || continue
    k get crd "$resource.w7panel.com" -o json > "$tmp/old"
    k get "$resource.w7panel.com" -A -o json > "$tmp/list"
    if [ "$resource" = appgroups ]; then
      [ -s "$transition" ] || fail "missing transitional AppGroup schema"
      cp "$transition" "$tmp/new"
    else
      k create -f "$KO_DATA_PATH/crds/w7panel.com_workloads.yaml" --dry-run=client -o json > "$tmp/new"
    fi
    jq -e --arg r "$resource" --slurpfile old "$tmp/old" --slurpfile new "$tmp/new" --slurpfile list "$tmp/list" '
      def conflict($reason):
        error("unresolved scope conflict: "+$r+" "+.metadata.namespace+"/"+.metadata.name+": "+$reason);
      def convert:
        .metadata.namespace as $ns |
        (.metadata.finalizers // []) as $finalizers |
        ($finalizers - ["w7panel.com/finalizer","w7panel.com/finalizers","w7panel.com/appgroup-cleanup"]) as $unknown |
        if (.metadata.ownerReferences|length)>0 then conflict("ownerReferences")
        elif ($unknown|length)>0 then conflict("unknown finalizers: "+($unknown|join(",")))
        elif (.metadata.labels["w7panel.com/namespace"] // $ns)!=$ns then conflict("namespace label mismatch")
        elif $ns=="default" and (.metadata.name|startswith("w7ns.")) then conflict("reserved name")
        elif .metadata.deletionTimestamp and ($r!="appgroups" or ($finalizers|length)==0 or
             (.metadata.deletionGracePeriodSeconds // 0)!=0) then conflict("deletion in progress")
        elif .metadata.deletionTimestamp and (.metadata.annotations["w7.cc/uninstall-crds"] // "")!=""
          then conflict("CRD cleanup authorization bound to original UID")
        else . end |
        .metadata.labels["w7panel.com/namespace"]=$ns |
        if $ns!="default" then .metadata.name=("w7ns."+$ns+"."+.metadata.name) else . end |
        if (.metadata.name|length)>253 then error("target name exceeds 253 bytes") else . end |
        del(.metadata.namespace);
      if $old[0].spec.scope!="Namespaced" or $old[0].metadata.deletionTimestamp or
         $new[0].spec.scope!="Cluster" or $new[0].metadata.name!=$old[0].metadata.name or
         ($list[0].items|type)!="array" then error("invalid migration input") else . end |
      ($list[0].items|map(convert)) as $targets |
      if ($targets|map(.metadata.name)|unique|length)!=($targets|length) then error("duplicate group name") else . end |
      .[$r]={old:$old[0],new:($old[0]|.spec=$new[0].spec),source:$list[0].items,target:$targets}
    ' "$tmp/backup" > "$tmp/out"
    mv "$tmp/out" "$tmp/backup"
  done
  jq -e 'length>0' "$tmp/backup" >/dev/null
  micro=$(k get crd microapps.w7panel.com --ignore-not-found -o name)
  if [ -n "$micro" ] && jq -e '.appgroups' "$tmp/backup" >/dev/null; then
    k get microapps.w7panel.com -A -o json > "$tmp/micro"
    jq --slurpfile apps "$tmp/micro" '
      (.appgroups.source|INDEX(.metadata.uid)) as $owners |
      .refs=[$apps[0].items[].metadata as $m | $m.ownerReferences[]? |
        $owners[.uid].metadata as $owner | select($owner) |
        # A delete already in progress cannot switch to orphan propagation.
        if $owner.deletionTimestamp then
          error("deleting AppGroup "+$owner.namespace+"/"+$owner.name+" still owns MicroApp "+$m.namespace+"/"+$m.name)
        else . end |
        {namespace:$m.namespace,name:$m.name,uid:$m.uid,owner:.}]
    ' "$tmp/backup" > "$tmp/out"
    mv "$tmp/out" "$tmp/backup"
  fi
  gzip -c "$tmp/backup" > "$tmp/archive"
  # Stay below the API size limit even for a large Workload schema.
  split -b 600000 "$tmp/archive" "$tmp/chunk-"
  prefix="w7panel-scope-$uid-$(date +%s)"
  parts=""
  for chunk in "$tmp"/chunk-*; do
    part="$prefix-${chunk##*-}"
    k create secret generic "$part" -n kube-system --from-file="snapshot=$chunk" --dry-run=client -o json > "$tmp/secret"
    jq '.immutable=true | .metadata.labels["w7panel.com/group-scope-backup"]="v1"' "$tmp/secret" > "$tmp/sealed"
    k create -n kube-system -f "$tmp/sealed" >/dev/null
    parts="$parts $part"
  done
  hash=$(sha256sum "$tmp/archive")
  write_state --arg parts "$parts" --arg hash "${hash%% *}" '.data.parts=$parts | .data.hash=$hash'
}

load_snapshot() {
  : > "$tmp/readback"
  parts=$(jq -er .data.parts "$tmp/state")
  for part in $parts; do
    case "$part" in w7panel-scope-*) ;; *) fail "invalid backup reference" ;; esac
    k get secret "$part" -n kube-system -o jsonpath='{.data.snapshot}' > "$tmp/encoded"
    base64 -d < "$tmp/encoded" >> "$tmp/readback"
  done
  hash=$(sha256sum "$tmp/readback")
  [ "${hash%% *}" = "$(jq -er .data.hash "$tmp/state")" ] || fail "backup checksum mismatch"
  gzip -dc "$tmp/readback" > "$tmp/backup"
  jq -e '.appgroups or .workloads' "$tmp/backup" >/dev/null
}

# Remove only backed-up objects, never a replacement or an unknown dependent.
# All destructive actions run in the selected cluster under the upgrade identity.
remove_scope() {
  k get "$key" -A -o json > "$tmp/live"
  jq -ce --arg current "$current" --slurpfile live "$tmp/live" '
    (if $current=="Namespaced" then .source else .target end) as $expected |
    [$live[0].items[] as $obj |
      ($expected | map(select(.metadata.name==$obj.metadata.name and .metadata.namespace==$obj.metadata.namespace)) | first) as $saved |
      if $saved==null or ($current=="Namespaced" and $obj.metadata.uid!=$saved.metadata.uid) or
         ($obj.metadata.deletionTimestamp and $saved.metadata.deletionTimestamp==null and
           ($obj.metadata.finalizers//[])!=["orphan"]) or
         ($current=="Namespaced" and ($obj.spec!=$saved.spec or $obj.status!=$saved.status or
           $obj.metadata.labels!=$saved.metadata.labels or $obj.metadata.annotations!=$saved.metadata.annotations)) or
         (($obj.metadata.finalizers//[])-($saved.metadata.finalizers//[])-
           (if $obj.metadata.deletionTimestamp and $saved.metadata.deletionTimestamp==null then ["orphan"] else [] end)|length)>0 or
         ($current=="Cluster" and $obj.metadata.annotations["w7panel.com/scope-source-uid"]!=$saved.metadata.uid)
      then error("unexpected resource: "+$obj.metadata.name) else $obj.metadata end]
  ' "$tmp/plan" > "$tmp/remove"
  jq -c '.[]' "$tmp/remove" > "$tmp/rows"
  while IFS= read -r row; do
    name=$(printf '%s' "$row" | jq -er .name)
    namespace=$(printf '%s' "$row" | jq -r '.namespace // ""')
    set --
    if [ -n "$namespace" ]; then set -- -n "$namespace"; fi
    # A pending uninstall is in the verified snapshot. Release only panel
    # finalizers here, leaving orphan removal to the garbage collector.
    if printf '%s' "$row" | jq -e '((.finalizers//[])-["orphan"]|length)>0' >/dev/null; then
      patch=$(printf '%s' "$row" | jq -c '{metadata:{resourceVersion:.resourceVersion,finalizers:null}}')
      k patch "$key" "$name" "$@" --type=merge -p "$patch" >/dev/null
    fi
    if printf '%s' "$row" | jq -e '.deletionTimestamp' >/dev/null; then
      k wait --for=delete "$key/$name" "$@" --timeout=90s
    else
      k delete "$key" "$name" "$@" --cascade=orphan --timeout=90s >/dev/null
    fi
  done < "$tmp/rows"
  k get "$key" -A -o json > "$tmp/live"
  jq -e '.items==[]' "$tmp/live" >/dev/null || fail "writes detected before CRD removal"
  k delete crd "$key" --timeout=90s >/dev/null
}

restore_objects() {
  jq -c --arg which "$which" '
    .[$which][] | .metadata.uid as $uid |
    del(.metadata.uid,.metadata.resourceVersion,.metadata.generation,.metadata.creationTimestamp,
        .metadata.managedFields,.metadata.selfLink,.metadata.annotations["kubectl.kubernetes.io/last-applied-configuration"]) |
    # On rollback a pending uninstall may still be the original object.
    # Keep its UID for identifying a recreation interrupted before DELETE.
    if $which=="target" then .metadata.annotations["w7panel.com/scope-source-uid"]=$uid
    elif .metadata.deletionTimestamp then .metadata.uid=$uid else . end
  ' "$tmp/plan" > "$tmp/rows"
  while IFS= read -r row; do
    printf '%s' "$row" > "$tmp/item"
    name=$(jq -er .metadata.name "$tmp/item")
    namespace=$(jq -r '.metadata.namespace // ""' "$tmp/item")
    set --
    if [ -n "$namespace" ]; then set -- -n "$namespace"; fi
    k get "$key" "$name" "$@" --ignore-not-found -o json > "$tmp/current"
    deleting=$(jq -r '.metadata.deletionTimestamp!=null' "$tmp/item")
    if [ "$deleting" = false ] && [ -s "$tmp/current" ] && jq -e '.metadata.deletionTimestamp' "$tmp/current" >/dev/null; then
      k wait --for=delete "$key/$name" "$@" --timeout=90s
      : > "$tmp/current"
    fi
    if [ "$deleting" = true ]; then
      jq --slurpfile live "$tmp/current" '
        if .metadata.uid and .metadata.uid!=$live[0].metadata.uid and .metadata.annotations["w7panel.com/scope-source-uid"]==null then
          .metadata.annotations["w7panel.com/scope-source-uid"]=.metadata.uid
        else . end |
        del(.metadata.uid,.metadata.deletionTimestamp,.metadata.deletionGracePeriodSeconds)
      ' "$tmp/item" > "$tmp/pending"
      mv "$tmp/pending" "$tmp/item"
    fi
    if [ ! -s "$tmp/current" ]; then
      k create -f "$tmp/item" "$@" -o json > "$tmp/current"
    else
      jq -e --slurpfile item "$tmp/item" '
        .spec==$item[0].spec and
        .metadata.annotations["w7panel.com/scope-source-uid"]==$item[0].metadata.annotations["w7panel.com/scope-source-uid"]
      ' "$tmp/current" >/dev/null || fail "unexpected existing $key/$name"
      # Recovery after interruption between releasing a finalizer and deletion.
      if ! jq -e --slurpfile item "$tmp/item" '(.metadata.finalizers//[])==($item[0].metadata.finalizers//[])' "$tmp/current" >/dev/null; then
        jq -e '.metadata.deletionTimestamp==null and (.metadata.finalizers|length)==0' "$tmp/current" >/dev/null || fail "unexpected finalizers for $key/$name"
        jq --slurpfile item "$tmp/item" '{metadata:{resourceVersion:.metadata.resourceVersion,finalizers:$item[0].metadata.finalizers}}' "$tmp/current" > "$tmp/patch"
        k patch "$key" "$name" "$@" --type=merge --patch-file "$tmp/patch" -o json > "$tmp/patched"
        mv "$tmp/patched" "$tmp/current"
      fi
    fi
    # Kubernetes assigns deletionTimestamp. Replay a pending uninstall on the
    # restored UID in either direction, without waiting for paused controllers.
    if [ "$deleting" = true ] && jq -e '.metadata.deletionTimestamp==null' "$tmp/current" >/dev/null; then
      jq -e --slurpfile item "$tmp/item" '
        .metadata | select(.uid and .resourceVersion and (.finalizers|length)>0 and .finalizers==$item[0].metadata.finalizers) |
        {apiVersion:"v1",kind:"DeleteOptions",preconditions:{uid,resourceVersion}}
      ' "$tmp/current" > "$tmp/delete" || fail "cannot resume uninstall for $key/$name"
      path="/apis/w7panel.com/v1alpha1/${namespace:+namespaces/$namespace/}appgroups/$name"
      echo "group scope: resume pending uninstall $key/${namespace:+$namespace/}$name"
      k delete --raw "$path" -f "$tmp/delete" >/dev/null
    fi
    if [ "$resource" = workloads ] && jq -e '.status!=null' "$tmp/item" >/dev/null; then
      jq '{status}' "$tmp/item" > "$tmp/patch"
      k patch "$key" "$name" "$@" --subresource=status --type=merge --patch-file "$tmp/patch" >/dev/null
    fi
  done < "$tmp/rows"
  k get "$key" -A -o json > "$tmp/live"
  jq -e --slurpfile expected "$tmp/rows" '
    def id: [(.metadata.namespace//""),.metadata.name]|join("/");
    (.items|INDEX(id)) as $actual |
    (.items|length)==($expected|length) and all($expected[];
      . as $e | $actual[id] as $a |
      $a!=null and (($a.metadata.deletionTimestamp!=null)==($e.metadata.deletionTimestamp!=null)) and $a.spec==$e.spec and
      ($e.status==null or $a.status==$e.status) and ($a.metadata.finalizers//[])==($e.metadata.finalizers//[]) and
      (($e.metadata.labels//{})|to_entries|all(.[]; $a.metadata.labels[.key]==.value)) and
      (($e.metadata.annotations//{})|to_entries|all(.[]; $a.metadata.annotations[.key]==.value)))
  ' "$tmp/live" >/dev/null || fail "restored data mismatch for $key"
}

rebind_owners() {
  jq -c --arg which "$which" --slurpfile live "$tmp/live" '
    .appgroups[$which] as $expected | .refs[]? as $ref |
    ($expected|map(select(.metadata.uid==$ref.owner.uid))|first.metadata) as $old |
    ($live[0].items|map(select(.metadata.name==$old.name and .metadata.namespace==$old.namespace))|first.metadata) as $new |
    if $new.uid==null then error("missing restored owner") else $ref+{target:($ref.owner+{uid:$new.uid,name:$new.name})} end
  ' "$tmp/backup" > "$tmp/refs"
  while IFS= read -r ref; do
    name=$(printf '%s' "$ref" | jq -er .name)
    namespace=$(printf '%s' "$ref" | jq -er .namespace)
    k get microapps.w7panel.com "$name" -n "$namespace" -o json > "$tmp/micro"
    jq -e --argjson ref "$ref" '
      if .metadata.uid!=$ref.uid then error("MicroApp replaced") else . end |
      {metadata:{resourceVersion:.metadata.resourceVersion,ownerReferences:
        (((.metadata.ownerReferences//[])|map(select(.uid!=$ref.owner.uid and .uid!=$ref.target.uid)))+[$ref.target])}}
    ' "$tmp/micro" > "$tmp/patch"
    k patch microapps.w7panel.com "$name" -n "$namespace" --type=merge --patch-file "$tmp/patch" -o json > "$tmp/result"
    jq -e --argjson ref "$ref" 'any(.metadata.ownerReferences[]?; .uid==$ref.target.uid and .name==$ref.target.name)' "$tmp/result" >/dev/null
  done < "$tmp/refs"
}

reconcile() {
  if [ "$phase" = rollback ]; then
    desired=Namespaced; which=source; definition=old
  else
    desired=Cluster; which=target; definition=new
  fi
  for resource in appgroups workloads; do
    key="$resource.w7panel.com"
    if ! jq -e --arg r "$resource" 'has($r)' "$tmp/backup" >/dev/null; then continue; fi
    jq --arg r "$resource" '.[$r]' "$tmp/backup" > "$tmp/plan"
    echo "group scope: $phase $key -> $desired"
    k get crd "$key" --ignore-not-found -o json > "$tmp/definition"
    current=""
    if [ -s "$tmp/definition" ]; then
      if jq -e '.metadata.deletionTimestamp' "$tmp/definition" >/dev/null; then
        k wait --for=delete "crd/$key" --timeout=90s
      else
        current=$(jq -er .spec.scope "$tmp/definition")
      fi
    fi
    if [ -n "$current" ] && [ "$current" != "$desired" ]; then
      remove_scope
      current=""
    fi
    if [ -z "$current" ]; then
      jq --arg d "$definition" '.[$d] | del(.status,.metadata.uid,.metadata.resourceVersion,
        .metadata.generation,.metadata.creationTimestamp,.metadata.managedFields,.metadata.selfLink,
        .metadata.annotations["kubectl.kubernetes.io/last-applied-configuration"])' "$tmp/plan" > "$tmp/crd"
      k create -f "$tmp/crd" >/dev/null
    fi
    k wait --for=condition=Established "crd/$key" --timeout=90s >/dev/null
    cache="$tmp/discovery-$phase-$resource"
    [ "$(scope "$resource")" = "$desired" ] || fail "incorrect CRD scope"
    restore_objects
    if [ "$resource" = appgroups ]; then rebind_owners; fi
  done
}

# Failure rolls back from the verified durable snapshot. A killed Pod cannot
# run this trap: its replacement resumes the recorded direction idempotently.
verified=false
finish() {
  result=$?
  trap - EXIT
  trap 'rm -rf "$tmp"' EXIT
  if [ "$result" -ne 0 ]; then
    if [ "$phase" = restore ] && [ "$verified" = true ]; then
      echo "group scope: restoring original CRDs after migration failure" >&2
      write_state '.data.phase="rollback"'
      reconcile
      release_lock rolledback
    else
      release_lock "$phase"
    fi
  fi
  exit "$result"
}
trap finish EXIT
wait_controllers
if [ "$phase" = prepare ]; then snapshot; fi
load_snapshot
verified=true
if [ "$phase" = prepare ]; then write_state '.data.phase="restore"'; fi
reconcile
if [ "$phase" = rollback ]; then
  release_lock rolledback
  echo "group scope: rollback finished, stopping this upgrade" >&2
  exit 1
fi
release_lock complete
echo "group scope: verified, continue AppGroup layout migration"
