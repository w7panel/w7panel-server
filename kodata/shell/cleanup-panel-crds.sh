#!/bin/sh
set -eu
umask 077

# Run after the new panel is healthy. Set DELETE_OLD_CRDS=1 only after reviewing the archive.
archive=${1:?usage: cleanup-panel-crds.sh NEW_ARCHIVE_DIRECTORY}
[ ! -e "$archive" ] || { echo "archive already exists: $archive" >&2; exit 1; }
mkdir -m 700 "$archive"
KUBECTL=${KUBECTL:-kubectl}
old_group=w7panel.w7.com
new_group=w7panel.com
expected='apiclients appgroups bootstrapinstallations buildimages contactconfigs domainparseconfigs filingconfigs gpuclasses k3kconfigs k3sconfigs licenses loginconfigs microapps microappsettings oidcclients oversellingconfigs permissions privatedns sites users zpkinstalls'

crds=$($KUBECTL get crd -o json | jq -r '.items[].metadata.name | select(endswith(".w7panel.w7.com"))')
for crd in $crds; do
  resource=${crd%.$old_group}
  case " $expected " in *" $resource "*) ;; *) echo "unknown old CRD: $crd" >&2; exit 1 ;; esac
  $KUBECTL get crd "$crd" -o json > "$archive/$crd.crd.json"
  $KUBECTL get "$crd" -A -o json > "$archive/$crd.objects.json"
done

license_file="$archive/licenses.$old_group.objects.json"
if [ -f "$license_file" ]; then
  jq '[.items[] | {name:.metadata.name, certificate:.spec.license}]' "$license_file" > "$archive/legacy-license-certificates.json"
  jq -e 'all(.items[]; .metadata.name == "license")' "$license_file" >/dev/null || { echo 'unexpected License name' >&2; exit 1; }
  $KUBECTL get "users.$new_group" -o json | jq -e --slurpfile legacy "$license_file" '
    .items as $users | all($legacy[0].items[].spec; . as $old |
      any($users[]; .metadata.name == $old.founderSaName and
        .spec.license.appId == $old.appId and
        .spec.license.appSecret == $old.appSecret and
        .spec.license.founderSaName == $old.founderSaName))' >/dev/null || { echo 'User authorization does not match old License' >&2; exit 1; }
fi

for addon_crd in bootstrapinstallations.$old_group zpkinstalls.$old_group; do
  if [ -f "$archive/$addon_crd.crd.json" ]; then
    echo "old addon CRD still exists: $addon_crd; complete migrate-addon-crds.sh --apply and --cleanup separately first" >&2
    exit 1
  fi
done

for crd in $crds; do
  resource=${crd%.$old_group}
  case "$resource" in buildimages|contactconfigs|filingconfigs|licenses) continue ;; esac
  jq -c '.items[]' "$archive/$crd.objects.json" | while IFS= read -r old; do
    name=$(printf '%s' "$old" | jq -r '.metadata.name')
    namespace=$(printf '%s' "$old" | jq -r '.metadata.namespace // ""')
    uid=$(printf '%s' "$old" | jq -r '.metadata.uid')
    spec=$(printf '%s' "$old" | jq -cS '.spec | walk(if type == "object" then with_entries(select(.value != null)) else . end)')
    hash=$(printf '%s' "$spec" | sha256sum | cut -d ' ' -f 1)
    case "$resource/$name" in
      domainparseconfigs/domain-parse) target=domain-parse ;;
      loginconfigs/default) target=loginconfigs ;;
      k3kconfigs/*|k3sconfigs/*|oversellingconfigs/*|domainparseconfigs/*|loginconfigs/*) target="$resource-$name" ;;
      *) target=$name ;;
    esac
    case "$resource" in
      domainparseconfigs|loginconfigs|k3kconfigs|k3sconfigs|oversellingconfigs) target_resource="settings.$new_group" ;;
      *) target_resource="$resource.$new_group" ;;
    esac
    if [ -n "$namespace" ]; then
      current=$($KUBECTL get "$target_resource" "$target" -n "$namespace" -o json)
    else
      current=$($KUBECTL get "$target_resource" "$target" -o json)
    fi
    printf '%s' "$current" | jq -e --arg uid "$uid" --arg hash "$hash" '
      .metadata.annotations."w7panel.com/migrated-from-uid" == $uid and
      .metadata.annotations."w7panel.com/migrated-spec-sha256" == $hash' >/dev/null || {
        echo "unverified migration: $crd/$namespace/$name" >&2; exit 1;
      }
  done
done

if [ -f "$archive/filingconfigs.$old_group.objects.json" ] || [ -f "$archive/contactconfigs.$old_group.objects.json" ]; then
  setting=$($KUBECTL get "microappsettings.$new_group" default -n "${NAMESPACE:-default}" -o json)
  if [ -f "$archive/filingconfigs.$old_group.objects.json" ]; then
    printf '%s' "$setting" | jq -e --slurpfile legacy "$archive/filingconfigs.$old_group.objects.json" '
      .spec.general.filing as $f | all($legacy[0].items[];
        $f.icp == .spec.icpnumber and
        $f.publicSecurityNetworkFiling == .spec.location and
        $f.publicSecurityNetworkFilingNumber == .spec.number and
        $f.electronicBusinessLicense == .spec.license and
        $f.valueAddedTelecomBusinessLicense == .spec.tbol)' >/dev/null || { echo 'FilingConfig differs from MicroAppSetting/default' >&2; exit 1; }
  fi
  if [ -f "$archive/contactconfigs.$old_group.objects.json" ]; then
    printf '%s' "$setting" | jq -e --slurpfile legacy "$archive/contactconfigs.$old_group.objects.json" '
      ([.spec.general.contactConfigs[]? | {type,link,text,name,showName,selicon,icon,qrcode,style,index}] | sort_by(.name)) ==
      ([$legacy[0].items[].spec | {type,link,text,name,showName,selicon,icon,qrcode,style,index}] | sort_by(.name))' >/dev/null || { echo 'ContactConfig differs from MicroAppSetting/default' >&2; exit 1; }
  fi
fi

# Old group references on live resources would be garbage collected with the old AppGroups.
for resource in appgroups microapps microappsettings sites users; do
  $KUBECTL get "$resource.$new_group" -A -o json | jq -e '
    all(.items[]; all(.metadata.ownerReferences[]?; .apiVersion != "w7panel.w7.com/v1alpha1"))' >/dev/null || { echo "old owner reference remains on $resource.$new_group" >&2; exit 1; }
done
$KUBECTL get deployment,daemonset,statefulset,job,cronjob,configmap,secret,service,pvc -A -o json | jq -e '
  all(.items[]; all(.metadata.ownerReferences[]?; .apiVersion != "w7panel.w7.com/v1alpha1"))' >/dev/null || { echo 'old owner reference remains on Kubernetes resources' >&2; exit 1; }

echo "archive and verification complete: $archive"
[ "${DELETE_OLD_CRDS:-0}" = 1 ] || exit 0
for crd in $crds; do
  jq -r '.items[] | [.metadata.namespace // "-", .metadata.name, ((.metadata.finalizers // []) | length)] | @tsv' "$archive/$crd.objects.json" |
    while IFS="$(printf '\t')" read -r namespace name finalizer_count; do
      [ "$finalizer_count" -gt 0 ] || continue
      if [ "$namespace" = - ]; then
        $KUBECTL patch "$crd" "$name" --type=merge -p '{"metadata":{"finalizers":[]}}' >/dev/null
      else
        $KUBECTL patch "$crd" "$name" -n "$namespace" --type=merge -p '{"metadata":{"finalizers":[]}}' >/dev/null
      fi
    done
  $KUBECTL delete crd "$crd" --wait=false
done
echo 'old CRD deletion requested; check finalizers and object removal before treating cleanup as complete'
