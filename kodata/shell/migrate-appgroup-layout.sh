#!/bin/sh
# The only conversion between the flat and grouped AppGroup layouts.
# Never trace payloads: the spec can contain credentials and signed URLs.
set +x
set -eu
umask 077
resource=appgroups.w7panel.com
k() { "${KUBECTL:-kubectl}" "$@"; }

[ "$#" -eq 0 ] || { echo "AppGroup migration takes no arguments" >&2; exit 2; }
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
final="$KO_DATA_PATH/crds/w7panel.com_appgroups.yaml"
# Read the old capabilities before changing the scope and schema.
k get crd "$resource" --ignore-not-found -o json > "$tmp/live"
[ -s "$tmp/live" ] || echo '{}' > "$tmp/live"
# A completed API rename alone says nothing about the stored fields.
current=$(jq -r -f "$(dirname "$0")/appgroup-layout-ready.jq" "$tmp/live")
if [ "$current" != true ]; then
  # A missing queue on a batch-capable cluster may be an intentional deletion.
  # Record first-install intent in the write that introduces the new schema.
  k patch --local -f "$final" --type=merge -p '{}' -o json > "$tmp/crd"
  jq -e --slurpfile old "$tmp/live" '
    $old[0].metadata.annotations["w7panel.com/image-build-initialized"] as $seed |
    if $seed=="pending" or ($seed==null and
       ($old[0].spec.versions // [] | all(.schema.openAPIV3Schema.properties.status.properties.scheduling==null)))
    then .metadata.annotations["w7panel.com/image-build-initialized"]="pending" else . end |
    .spec.versions[].schema.openAPIV3Schema.properties.spec |= (
      del(.required) |
      .properties |= (. + .install.properties + .scheduling.properties +
        {title:{type:"string"},description:{type:"string"},logo:{type:"string"},upgradingVersion:{type:"string"}} |
        .addon.properties += {version:{type:"string"},upgradingVersion:{type:"string"}})
    ) |
    # Keep old Job records intact until the status patch has been verified.
    .spec.versions[].schema.openAPIV3Schema.properties.status |= (
      del(.required) |
      .properties |= (. + .runtime.properties + {
        version:{type:"string"}, deployStatus:{type:"string"},
        deployInfo:{type:"array",items:{type:"object","x-kubernetes-preserve-unknown-fields":true}}
      })
    )' "$tmp/crd" > "$tmp/transition"
fi

# Both upgrade Jobs use this order. Scope restore and legacy imports need to
# round-trip both layouts until all old AppGroups have been converted.
sh "$KO_DATA_PATH/shell/migrate-group-scope.sh" "$tmp/transition"
if [ "$current" != true ]; then
  k apply -f "$tmp/transition" --server-side --force-conflicts -o json > "$tmp/applied"
  jq -e '.spec.scope=="Cluster" and any(.spec.versions[]; .name=="v1alpha1" and .served and
    (.schema.openAPIV3Schema.properties | (.status.properties | .version and .deployInfo and .items and .install and .runtime) and
     (.spec.properties | .info and .install and .scheduling and .version and .resourceLimits)))' "$tmp/applied" >/dev/null
  k wait --for=condition=Established "crd/$resource" --timeout=60s
fi
for crd in "$KO_DATA_PATH"/crds/w7panel.com_*.yaml "$KO_DATA_PATH"/crds/addon.w7panel.com_*.yaml "$KO_DATA_PATH"/crds/microapp.w7.cc_*.yaml; do
  [ -f "$crd" ] && [ "$crd" != "$final" ] || continue
  k apply -f "$crd" --server-side --force-conflicts
done
sh "$KO_DATA_PATH/shell/migrate-legacy-crds.sh"

plan() {
  k get "$resource" -A -o json > "$tmp/list"
  jq -c '
    def filled: select(.!=null and .!="");
    def compact: with_entries(select(.value!=null and .value!="" and .value!={} and .value!=[]));
    def merge_checked($old; $new):
      reduce ($old|keys[]) as $k (($new // {});
        if has($k) and .[$k]!=$old[$k] then error("conflicting value for "+$k)
        else .[$k]=$old[$k] end);
    def convert_status:
      if .status==null then . else
        .status |= (
          # Drop only nulls so false and explicitly empty lists survive conversion.
          ({version,phase:.deployStatus} | with_entries(select(.value!=null))) as $install |
          ({ready,isZeroReplicas,items} | with_entries(select(.value!=null))) as $runtime |
          .install=({phase:""} + merge_checked($install;.install)) |
          .runtime=({ready:false,isZeroReplicas:false,items:[]} + merge_checked($runtime;.runtime)) |
          del(.version,.deployStatus,.deployInfo,.items,.ready,.isZeroReplicas)
        )
      end;
    def convert_spec:
      .spec as $s |
      (($s.identifie|filled) // ($s.addon.name|filled) // .metadata.name) as $name |
      # An explicit editable value (including an empty string) wins.
      .spec.info = (({name:$name, title:(($s.title|filled) // $s.addon.title),
        description:(($s.description|filled) // $s.addon.description), icon:(($s.logo|filled) // $s.addon.iconUrl)} | compact) + ($s.info // {})) |
      if $s.addon then del(.spec.addon.version,.spec.addon.upgradingVersion) else . end |
      if .metadata.annotations["w7panel.com/parent-root"]=="true" then
        .spec.install={type:"custom"}
      else
        ($s | {type,isHelm,helmConfig,zpkUrl,version:((.upgradingVersion|filled) // (.version|filled) // (.addon.upgradingVersion|filled) // .addon.version)} | compact) as $install |
        if $install!={} then .spec.install=merge_checked($install;$s.install) else . end |
        if (.spec.install.zpkUrl // "")=="" and ($name=="w7panel-offline" or $name=="w7panel_offline")
        then .spec.install.zpkUrl="https://zpk.w7.cc/zpk/respo/info/w7panel_offline" else . end |
        (($s.version|filled) // ($s.addon.version|filled) // "") as $actual |
        # Old first installs stored the requested version before success.
        # A distinct upgrade target is evidence of a prior installed version.
        ((.status.install.phase // .status.deployStatus // "") as $state |
          (["failed","deploying","unknown"] | index($state))!=null and
          ($install.version // "")==$actual) as $unconfirmed |
        (.status.install.version // .status.version // "") as $installed |
        if $actual!="" and $installed!="" and $installed!=$actual then
          error("conflicting value for status.install.version")
        elif ($unconfirmed|not) and $actual!="" and $installed=="" then
          .status.version=$actual
        else . end
      end |
      ($s | {nodeLabels,tolerations,placementStrategy,queueingStrategy,resourceLimits} | compact) as $policy |
      if $policy!={} then .spec.scheduling=merge_checked($policy;$s.scheduling) else . end |
      del(.spec.title,.spec.description,.spec.logo,.spec.type,.spec.isHelm,.spec.helmConfig,
          .spec.zpkUrl,.spec.version,.spec.upgradingVersion,.spec.nodeLabels,.spec.tolerations,
          .spec.placementStrategy,.spec.queueingStrategy,.spec.resourceLimits);
    if (.items|type)!="array" then error("invalid AppGroup list") else .items[] end |
    . as $before |
    if (.spec|type)!="object" or (.metadata.resourceVersion // "")=="" then error("invalid AppGroup") else . end |
    # Converted objects are immutable on retry, even if a user cleared a field.
    (.spec.info==null or (.spec|has("title") or has("description") or has("logo") or has("type") or
      has("isHelm") or has("helmConfig") or has("zpkUrl") or has("version") or has("upgradingVersion") or
      has("nodeLabels") or has("tolerations") or has("placementStrategy") or has("queueingStrategy") or has("resourceLimits")) or
      .spec.addon.version!=null or .spec.addon.upgradingVersion!=null) as $oldSpec |
    try (if $oldSpec then convert_spec else . end | convert_status)
    catch error($before.metadata.name+": "+.) |
    select(.spec!=$before.spec or .status!=$before.status) |
    {name:.metadata.name,patch:(
      [{op:"test",path:"/metadata/resourceVersion",value:.metadata.resourceVersion},
       {op:"add",path:"/spec",value:.spec}] +
      (if .status!=$before.status then [{op:"add",path:"/status",value:.status}] else [] end))}
  ' "$tmp/list" > "$tmp/plan"
}

if [ "$current" != true ]; then
  plan
  while IFS= read -r row; do
    name=$(printf '%s' "$row" | jq -er .name)
    echo "Migrating AppGroup: $name"
    printf '%s' "$row" | jq -e .patch > "$tmp/patch"
    k patch "$resource" "$name" --type=json --patch-file "$tmp/patch" -o json > "$tmp/result"
    jq -e --slurpfile patch "$tmp/patch" '
      .spec==$patch[0][1].value and (($patch[0]|length)==2 or .status==$patch[0][2].value)
    ' "$tmp/result" >/dev/null || { echo "AppGroup verification failed: $name" >&2; exit 1; }
  done < "$tmp/plan"
  if [ -s "$tmp/plan" ]; then plan; fi
  [ ! -s "$tmp/plan" ] || { echo "AppGroups changed during migration, retry before installing the final CRD" >&2; exit 1; }

  # Seed the build queue once. Never overwrite an existing AppGroup or
  # recreate a queue that the administrator disabled on a previous upgrade.
  if jq -e '.metadata.annotations["w7panel.com/image-build-initialized"]=="pending"' "$tmp/applied" >/dev/null; then
    existing=$(k get "$resource" image-build --ignore-not-found -o name)
    if [ -z "$existing" ]; then
      k create -f "$KO_DATA_PATH/yaml/image-build-appgroup.yaml"
    fi
    k annotate crd "$resource" w7panel.com/image-build-initialized=true --overwrite >/dev/null
  fi
fi
k apply -f "$final" --server-side --force-conflicts

# Migrate before handing admission back to the normal panel. On a failed
# task patch, still restore normal service after the migration lock is released.
tasks_result=0
task_marker=w7panel.com/panel-tasks-migrated
k get crd "$resource" -o json > "$tmp/current"
domain_marker=w7panel.com/domain-summary-migration-complete
if ! jq -e --arg key "$domain_marker" '.metadata.annotations[$key]=="true"' "$tmp/current" >/dev/null; then
  k wait --for=condition=Established "crd/$resource" --timeout=60s
  sh "$KO_DATA_PATH/shell/migrate-appgroup-domains.sh" --apply
  k annotate crd "$resource" "$domain_marker=true" --overwrite >/dev/null
fi
build_marker=w7panel.com/build-group-labels-migrated
if ! jq -e --arg key "$build_marker" '.metadata.annotations[$key]=="true"' "$tmp/current" >/dev/null; then
  # Match the original template in each namespace, including clusters that
  # already migrated their tasks. Never recreate a disabled queue.
  k wait --for=condition=Established "crd/$resource" --timeout=60s
  k patch --local -f "$KO_DATA_PATH/yaml/image-build-appgroup.yaml" --type=merge -p '{}' -o json > "$tmp/build-template"
  k get "$resource" -l w7panel.com/resource-type=batch -o json > "$tmp/batches"
  jq -r --slurpfile template "$tmp/build-template" '
    $template[0] as $seed |
    .items[] | .metadata as $m | $m.labels["w7panel.com/namespace"] as $ns |
    select($ns!=null and $ns!="" and $m.deletionTimestamp==null and
      $m.name==((if $ns=="default" then "" else $ns+"." end)+$seed.metadata.name) and
      .spec.identifie==$seed.spec.identifie and .spec.scheduling.queueingStrategy==$seed.spec.scheduling.queueingStrategy and
      .spec.scheduling.resourceLimits.resources.pods!=null and
      ($m.labels["w7panel.com/core-app"]!="true" or $m.labels["w7panel.com/deny-delete"]!="true")) |
    if ($m.resourceVersion // "")=="" then error("missing AppGroup resourceVersion") else [$m.name,$m.resourceVersion] | @tsv end
  ' "$tmp/batches" > "$tmp/build-groups"
  while read -r name version; do
    k label "$resource" "$name" w7panel.com/core-app=true w7panel.com/deny-delete=true --resource-version="$version" --overwrite
  done < "$tmp/build-groups"
  k annotate crd "$resource" "$build_marker=true" --overwrite >/dev/null
fi
if ! jq -e --arg key "$task_marker" '.metadata.annotations[$key]=="true"' "$tmp/current" >/dev/null; then
  k wait --for=condition=Established "crd/$resource" --timeout=60s
  sh "$KO_DATA_PATH/shell/migrate-panel-tasks.sh" || tasks_result=$?
  if [ "$tasks_result" -eq 0 ]; then
    k annotate crd "$resource" "$task_marker=true" --overwrite >/dev/null || tasks_result=$?
  fi
fi

# Never restart a controller while a concurrent upgrade still holds the lock.
if [ "$tasks_result" -ne 0 ]; then
  phase=$(k get configmap w7panel-group-scope-v1 -n kube-system --ignore-not-found -o jsonpath='{.data.phase}')
  [ "$phase" != tasks ] || exit "$tasks_result"
fi
# A retry after publishing the final CRD must also finish the handover.
if [ -n "${GROUP_MIGRATION_POD:-}" ] && [ -n "${DEPLOYMENT_NAME:-}" ]; then
  ns=${GROUP_MIGRATION_NAMESPACE:-${NAMESPACE:-default}}
  selector="app=$DEPLOYMENT_NAME,w7panel.com/group-transition=true"
  pending=$(k get pods -n "$ns" -l "$selector" -o name)
  if [ -n "$pending" ]; then
    k wait --for=condition=Established "crd/$resource" crd/workloads.w7panel.com --timeout=60s
    k rollout restart "deployment/$DEPLOYMENT_NAME" -n "$ns"
    k rollout status "deployment/$DEPLOYMENT_NAME" -n "$ns" --timeout=300s
    # A transitional replacement must not be mistaken for an active controller.
    k wait --for=delete pods -n "$ns" -l "$selector" --timeout=90s
  fi
fi
exit "$tasks_result"
