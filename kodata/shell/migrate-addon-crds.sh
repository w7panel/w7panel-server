#!/bin/sh
# Offline, resumable record migration. Requires kubectl + jq, no market requests.
set -eu
umask 077
KUBECTL="${KUBECTL:-kubectl}"
MODE=apply
STOPPED=false
SELECTED_MODE=""
BACKUP="${ADDON_MIGRATION_BACKUP_DIR:-./addon-migration-$(date +%Y%m%d-%H%M%S)}"
RESUME=""
while [ "$#" -gt 0 ]; do
 case "$1" in
  --apply|--cleanup)
   requested_mode="${1#--}"
   if [ -n "$SELECTED_MODE" ] && [ "$SELECTED_MODE" != "$requested_mode" ]; then
    echo '--apply and --cleanup are independent modes; run them separately.' >&2; exit 2
   fi
   MODE="$requested_mode"; SELECTED_MODE="$requested_mode";;
  --controllers-stopped) STOPPED=true;;
  --backup-dir) shift; BACKUP="$1";;
  --resume-dir) shift; RESUME="$1";;
  *) echo "usage: $0 [--apply|--cleanup] [--controllers-stopped] [--backup-dir DIR] [--resume-dir DIR]" >&2; exit 2;;
 esac
 shift
done
command -v "$KUBECTL" >/dev/null
command -v jq >/dev/null
# Never overwrite a backup from an earlier invocation.
mkdir -p "$BACKUP"
RUN="$BACKUP/run-$(date +%Y%m%d-%H%M%S)-$$"
mkdir "$RUN"
get_list() {
 "$KUBECTL" get "$1" -A --ignore-not-found -o json > "$2"
 [ -s "$2" ] || printf '{"items":[]}' > "$2"
}
for resource in bootstrapinstallations zpkinstalls bootstrapprofiles; do
 "$KUBECTL" get crd "$resource.w7panel.w7.com" --ignore-not-found -o json > "$RUN/$resource.crd.json"
 if [ -s "$RUN/$resource.crd.json" ]; then
  get_list "$resource.w7panel.w7.com" "$RUN/$resource.json"
 else
  printf '{"items":[]}' > "$RUN/$resource.json"
 fi
done
# The new controller respects migration-hold. Wait for the rolling upgrade
# instead of stopping the HTTP and webhook servers with the legacy controller.
prepare_controllers() {
 [ "$STOPPED" = false ] || return 0
 recover_only="${1:-false}"
 panel_ns="${NAMESPACE:-$(cat /var/run/secrets/kubernetes.io/serviceaccount/namespace 2>/dev/null || printf default)}"
 "$KUBECTL" get deployments -A -o json > "$RUN/controllers.json"
 jq -r --arg recover_only "$recover_only" --arg name "${DEPLOYMENT_NAME:-}" --arg ns "$panel_ns" '
  .items[] | select(
    (if $name!="" then .metadata.name==$name and .metadata.namespace==$ns
     else any(.spec.template.spec.containers[]?;
       any(.env[]?; (.name=="K8S_WATCH" or .name=="APP_WATCH") and ((.value // "")|ascii_downcase)=="true") and
       any((.args // [])+(.command // []) | .[]; .=="server:start")) end) and
    ($recover_only!="true" or .metadata.annotations["addon.w7panel.com/migration-replicas"]!=null)) |
  [.metadata.namespace,.metadata.name,.metadata.uid]|@tsv' "$RUN/controllers.json" > "$RUN/controllers.tsv"
 if [ "$recover_only" != true ] && [ -n "${DEPLOYMENT_NAME:-}" ] && [ ! -s "$RUN/controllers.tsv" ]; then
  echo "Panel Deployment not found: $panel_ns/$DEPLOYMENT_NAME" >&2
  exit 1
 fi
 while IFS="$(printf '\t')" read -r controller_ns controller_name controller_uid; do
  [ -n "$controller_name" ] || continue
  "$KUBECTL" get deployment "$controller_name" -n "$controller_ns" -o json > "$RUN/controller-current.json"
  jq -e --arg uid "$controller_uid" '.metadata.uid==$uid' "$RUN/controller-current.json" >/dev/null
  # Recover an interrupted old upgrade only. Never overwrite a live replica count.
  if jq -e '.metadata.annotations["addon.w7panel.com/migration-replicas"]!=null' "$RUN/controller-current.json" >/dev/null; then
   jq '.metadata.annotations["addon.w7panel.com/migration-replicas"] as $saved |
      if .spec.replicas==0 then .spec.replicas=($saved|tonumber) else . end |
      del(.metadata.annotations["addon.w7panel.com/migration-replicas"],.status,.metadata.managedFields)' \
      "$RUN/controller-current.json" > "$RUN/controller-restore.json"
   "$KUBECTL" replace -f "$RUN/controller-restore.json" >/dev/null
  fi
  "$KUBECTL" rollout status "deployment/$controller_name" -n "$controller_ns" --timeout=120s
 done < "$RUN/controllers.tsv"
}
if [ "$MODE" = cleanup ]; then
 for resource in bootstrapinstallations zpkinstalls; do
  if [ "$(jq '.items|length' "$RUN/$resource.json")" -ne 0 ]; then echo "Refusing cleanup: $resource still contains records" >&2; exit 1; fi
 done
 prepare_controllers
 # BootstrapProfile no longer has a runtime controller. Retire its backed-up
 # records only after every active installation has been migrated.
 jq -r '.items[].metadata.name' "$RUN/bootstrapprofiles.json" | while IFS= read -r name; do
  "$KUBECTL" get bootstrapprofiles.w7panel.w7.com "$name" -o json | jq '.metadata.finalizers=[]|del(.status,.metadata.managedFields)' | "$KUBECTL" replace -f - >/dev/null
  "$KUBECTL" delete bootstrapprofiles.w7panel.w7.com "$name" --wait=false >/dev/null
 done
 for resource in bootstrapinstallations zpkinstalls bootstrapprofiles; do "$KUBECTL" delete crd "$resource.w7panel.w7.com" --ignore-not-found; done
 exit 0
fi
"$KUBECTL" wait --for=condition=Established crd/bootstrapinstalls.addon.w7panel.com crd/installs.addon.w7panel.com --timeout=60s
get_list bootstrapinstalls.addon.w7panel.com "$RUN/bootstrapinstalls.json"
get_list installs.addon.w7panel.com "$RUN/installs.json"
# A retry can still have held destinations after the sources were removed.
if [ -z "$RESUME" ] && jq -es '
  all(.[]; (.items|type)=="array") and
  (.[0].items + .[1].items | length)==0 and
  ([.[2].items[], .[3].items[]] | all(.metadata.annotations |
    .["addon.w7panel.com/migration-hold"]!="true" or .["addon.w7panel.com/migrated-from"]==null))
' "$RUN/bootstrapinstallations.json" "$RUN/zpkinstalls.json" "$RUN/bootstrapinstalls.json" "$RUN/installs.json" >/dev/null; then
 prepare_controllers true
 echo "No legacy installation records to migrate."
 exit 0
fi
get_list appgroups.w7panel.com "$RUN/stored-appgroups.json"
jq '.items |= map(if .metadata.namespace then . else
  .metadata.namespace=.metadata.labels["w7panel.com/namespace"] |
  .metadata.storedName=.metadata.name |
  if .metadata.namespace!="default" then
    .metadata.namespace as $ns | .metadata.name |= ltrimstr("w7ns."+$ns+".")
  else . end end)' "$RUN/stored-appgroups.json" > "$RUN/appgroups.json"
# Plan record migration without loading users, credentials or market artifacts.
# No missing application is installed by this script.
if [ -n "$RESUME" ]; then
 cp "$RESUME/plan.json" "$RUN/plan.json"
else
jq -n --slurpfile boots "$RUN/bootstrapinstallations.json" --slurpfile installs "$RUN/zpkinstalls.json" \
 --slurpfile apps "$RUN/appgroups.json" '
 [($boots[0].items[]|{old:.,type:"bootstrap"}),($installs[0].items[]|{old:.,type:"install"})] |
 map(. as $row | .old as $old |
  (if .type=="bootstrap" then ($old.spec.target.namespace // "default") else ($old.status.namespace // $old.spec.namespace // $old.metadata.namespace) end) as $ns |
  (if .type=="bootstrap" then $old.spec.target.releaseName else ($old.status.releaseName // $old.spec.releaseName) end) as $release |
  ($apps[0].items|map(select(.metadata.namespace==$ns and .metadata.name==$release))|first) as $app |
  (($old.metadata.namespace // "_")+"/"+$old.metadata.name) as $key |
  {old:$old,type:$row.type,namespace:$ns,release:$release,app:$app,
   key:($row.type+":"+$key),
   new:{apiVersion:"addon.w7panel.com/v1alpha1",kind:(if $row.type=="bootstrap" then "BootstrapInstall" else "Install" end),
    metadata:{name:$old.metadata.name,labels:($old.metadata.labels // {}),annotations:{"addon.w7panel.com/migration-hold":"true","addon.w7panel.com/migrated-from":$old.metadata.uid}},
    spec:$old.spec}}
  | if .type=="install" then .new.metadata.namespace=$ns | .new.spec.namespace=$ns | .new.spec.releaseName=$release | .new.spec.updatePolicy="Manual" | .new.spec.version=($app.status.install.version // $app.status.version // $app.spec.version // $old.spec.version // "") else . end
 )' > "$RUN/plan.json"
fi
jq --slurpfile boots "$RUN/bootstrapinstalls.json" --slurpfile installs "$RUN/installs.json" --slurpfile apps "$RUN/appgroups.json" '
 . as $plan |
 [($boots[0].items[]|{record:.,type:"bootstrap"}),($installs[0].items[]|{record:.,type:"install"})] |
 map(select(.record.metadata.annotations["addon.w7panel.com/migration-hold"]=="true" and
            .record.metadata.annotations["addon.w7panel.com/migrated-from"]!=null)) |
 map(. as $row | .record as $record |
  $record.metadata.annotations["addon.w7panel.com/migrated-from"] as $uid |
  select(all($plan[]; .old.metadata.uid!=$uid)) |
  (if .type=="bootstrap" then ($record.spec.target.namespace // "default") else $record.metadata.namespace end) as $ns |
  (if .type=="bootstrap" then $record.spec.target.releaseName else $record.spec.releaseName end) as $release |
  {type:$row.type,namespace:$ns,release:$release,key:($row.type+":"+$record.metadata.name),
   old:{metadata:{name:$record.metadata.name,namespace:(if $row.type=="install" then $ns else null end),uid:$uid},spec:$record.spec},
   new:$record,app:($apps[0].items|map(select(.metadata.namespace==$ns and .metadata.name==$release))|first)}) |
 $plan+.' "$RUN/plan.json" > "$RUN/plan-recovered.json"
mv "$RUN/plan-recovered.json" "$RUN/plan.json"
# Old CRDs have no persistent user or purchase binding. Remove inferred fields
# from plans made by previous script versions; preserve explicit installation options.
# Legacy Bootstrap generated its root option at runtime. Persist only that minimum
# when absent, including when resuming a plan made before this normalization.
jq 'map(del(.new.spec.userRef,.new.spec.buyerConsoleUid,.new.spec.targetUsername,.new.spec.panelTokenRef,.new.spec.reinstall,.user,.buyer,.unresolved)
 | if .type=="bootstrap" then
     .new.spec.artifact.identifie as $root |
     if any(.new.spec.installOptions.items[]?; .identifie==$root) then .
     else .new.spec.installOptions.items = ((.new.spec.installOptions.items // []) + [{identifie:$root,replicas:1}]) end
   else . end)'  "$RUN/plan.json" > "$RUN/plan-clean.json"
mv "$RUN/plan-clean.json" "$RUN/plan.json"
jq -e 'all(.[]; (.namespace|type=="string" and length>0) and (.release|type=="string" and length>0) and (.old.metadata.deletionTimestamp==null))' "$RUN/plan.json" >/dev/null || { echo 'Invalid target or deleting legacy record; resolve before migration.' >&2; exit 1; }
jq -r '.[]|[.key,.namespace,.release,(if .app==null then "APP_MISSING_HOLD" else "ADOPT" end)]|@tsv' "$RUN/plan.json" | tee "$RUN/report.tsv"
echo "Backup and plan: $RUN"
# All new CRDs must exist before any record is changed.
"$KUBECTL" get crd bootstrapinstalls.addon.w7panel.com installs.addon.w7panel.com >/dev/null
count=$(jq 'length' "$RUN/plan.json")
if [ "$count" -eq 0 ]; then
 prepare_controllers true
 echo "No legacy installation records to migrate."
 exit 0
fi
prepare_controllers
index=0
while [ "$index" -lt "$count" ]; do
 jq ".[${index}]" "$RUN/plan.json" > "$RUN/item.json"
 type=$(jq -r .type "$RUN/item.json"); namespace=$(jq -r .namespace "$RUN/item.json"); release=$(jq -r .release "$RUN/item.json")
 name=$(jq -r .old.metadata.name "$RUN/item.json"); oldns=$(jq -r '.old.metadata.namespace // "default"' "$RUN/item.json")
 olduid=$(jq -r .old.metadata.uid "$RUN/item.json")
 if [ "$type" = bootstrap ]; then oldresource=bootstrapinstallations.w7panel.w7.com; newresource=bootstrapinstalls.addon.w7panel.com; else oldresource=zpkinstalls.w7panel.w7.com; newresource=installs.addon.w7panel.com; fi
 # Refuse preexisting destinations unless they were created for this exact source UID.
 "$KUBECTL" get "$newresource" "$name" -n "$namespace" --ignore-not-found -o json > "$RUN/current.json"
 if [ -s "$RUN/current.json" ]; then
  if ! jq -e --arg uid "$olduid" '.metadata.annotations["addon.w7panel.com/migrated-from"]==$uid' "$RUN/current.json" >/dev/null; then
   if [ "$type" = bootstrap ] && jq -e --slurpfile item "$RUN/item.json" '
    .metadata.annotations["addon.w7panel.com/migrated-from"] != null and
    .spec.target == $item[0].new.spec.target and
    .spec.artifact.identifie == $item[0].new.spec.artifact.identifie
   ' "$RUN/current.json" >/dev/null; then
    echo "skip recreated legacy $oldresource/$name: existing $newresource already owns the same target"
    index=$((index+1))
    continue
   fi
   echo "Destination conflict: $newresource/$name" >&2; exit 1
  fi
 else
  jq .new "$RUN/item.json" | "$KUBECTL" create -f - -o json > "$RUN/current.json"
 fi
 # Confirm the backed-up application still exists unchanged by UID; same-name
 # applications are shared targets, so no owner/source/install-ID binding is required.
 if [ "$(jq '.app!=null' "$RUN/item.json")" = true ]; then
  stored=$(jq -r '.app.metadata.storedName // ""' "$RUN/item.json")
  if [ -n "$stored" ]; then set -- "$stored"; else set -- "$release" -n "$namespace"; fi
  "$KUBECTL" get appgroups.w7panel.com "$@" -o json > "$RUN/app-current.json"
  jq -e --slurpfile item "$RUN/item.json" '.metadata.uid==$item[0].app.metadata.uid' "$RUN/app-current.json" >/dev/null || { echo "Application changed since backup: $namespace/$release" >&2; exit 1; }
 fi
  # Cross-namespace credentials require explicit copying; never silently read another namespace.
 if [ "$type" = install ] && [ "$oldns" != "$namespace" ]; then
  mkdir -p "$RUN/secrets-$index"
  refs=$(jq -r '[.old.spec.thirdpartyCDTokenRef.name,.old.spec.registryAuthRef.name]|map(select(.!=null))|unique|.[]' "$RUN/item.json")
  for secret in $refs; do
   "$KUBECTL" get secret "$secret" -n "$oldns" -o json > "$RUN/secrets-$index/$secret.json"
   "$KUBECTL" get secret "$secret" -n "$namespace" --ignore-not-found -o json > "$RUN/secret-target.json"
   if [ -s "$RUN/secret-target.json" ]; then
    jq -e --slurpfile source "$RUN/secrets-$index/$secret.json" '.data==$source[0].data and .type==$source[0].type' "$RUN/secret-target.json" >/dev/null || { echo 'Secret destination conflict' >&2; exit 1; }
   else
    jq --arg ns "$namespace" '{apiVersion:"v1",kind:"Secret",metadata:{name:.metadata.name,namespace:$ns},type:.type,data:.data}' "$RUN/secrets-$index/$secret.json" | "$KUBECTL" create -f - >/dev/null
   fi
  done
 fi
 # Arm new finalizer before removing the legacy one. Only remove the known old
 # uninstall finalizer; unrelated finalizers are preserved and block retirement.
 "$KUBECTL" get "$newresource" "$name" -n "$namespace" -o json | jq --arg type "$type" '
  if $type=="bootstrap" then
   .spec.artifact.identifie as $root |
   if any(.spec.installOptions.items[]?; .identifie==$root) then .
   else .spec.installOptions.items=((.spec.installOptions.items // [])+[{identifie:$root,replicas:1}]) end
  else . end |
  .metadata.finalizers=((.metadata.finalizers // [])+["addon.w7panel.com/uninstall"]|unique)|del(.status,.metadata.managedFields)'  | "$KUBECTL" replace -f - >/dev/null
 "$KUBECTL" get "$oldresource" "$name" -n "$oldns" --ignore-not-found -o json > "$RUN/old-current.json"
 if [ -s "$RUN/old-current.json" ]; then
 jq -e --arg uid "$olduid" '.metadata.uid==$uid' "$RUN/old-current.json" >/dev/null
 jq '.metadata.finalizers=((.metadata.finalizers // [])|map(select(.!="w7.cc/installation-uninstall")))|del(.status,.metadata.managedFields)' "$RUN/old-current.json" | "$KUBECTL" replace -f - >/dev/null
 "$KUBECTL" delete "$oldresource" "$name" -n "$oldns" --wait=false >/dev/null
 fi
 # Migration gating belongs to the script, never the runtime controller.
 # --wait=false can leave a legacy record terminating behind an unrelated
 # finalizer. Never unfreeze its replacement until retirement is confirmed.
 "$KUBECTL" get "$oldresource" "$name" -n "$oldns" --ignore-not-found -o json > "$RUN/legacy-retirement.json"
 if [ -s "$RUN/legacy-retirement.json" ]; then
  echo "Legacy record $oldresource/$name still exists; replacement remains frozen. Resolve its finalizers and retry with --resume-dir $RUN." >&2
  exit 1
 fi
 # Keep missing apps on hold. Otherwise release with a
 # generation marker that suppresses market lookup and upgrade on first adoption.
 if [ "$(jq '.app!=null' "$RUN/item.json")" = true ]; then
  "$KUBECTL" get "$newresource" "$name" -n "$namespace" -o json | jq '.metadata.annotations["addon.w7panel.com/migration-hold"]="false"|.metadata.annotations["addon.w7panel.com/adopt-generation"]=(.metadata.generation|tostring)|del(.status,.metadata.managedFields)' | "$KUBECTL" replace -f - >/dev/null
 fi
 index=$((index+1))
done
echo 'Record migration complete. Review held records, then run --cleanup after all legacy records (including profiles) are retired.'
