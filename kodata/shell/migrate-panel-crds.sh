#!/bin/sh
set -eu

KUBECTL="${KUBECTL:-kubectl}"
old_group=w7panel.w7.com
new_group=w7panel.com
version=v1alpha1

copy_object() {
  old_resource=$1
  new_resource=$2
  old_name=$3
  name=$4
  namespace=$5
  setting=$6

  if [ -n "$namespace" ]; then
    old=$($KUBECTL get "$old_resource" "$old_name" -n "$namespace" -o json)
    target=$($KUBECTL get "$new_resource" "$name" -n "$namespace" --ignore-not-found -o json)
  else
    old=$($KUBECTL get "$old_resource" "$old_name" -o json)
    target=$($KUBECTL get "$new_resource" "$name" --ignore-not-found -o json)
  fi
  old_uid=$(printf '%s' "$old" | jq -r '.metadata.uid')
  [ -n "$old_uid" ] && [ "$old_uid" != null ] || { echo "missing source UID: $old_resource/$old_name" >&2; exit 1; }
  [ "$(printf '%s' "$old" | jq -r '.metadata.deletionTimestamp // ""')" = "" ] || { echo "deleting source: $old_resource/$old_name" >&2; exit 1; }
  # kubectl apply treats null object fields as deletions; compare their stored form.
  old_spec=$(printf '%s' "$old" | jq -cS '.spec | walk(if type == "object" then with_entries(select(.value != null)) else . end)')
  old_hash=$(printf '%s' "$old_spec" | sha256sum | cut -d ' ' -f 1)
  expected=$old_spec
  if [ "$setting" = true ]; then
    expected=$(printf '%s' "$old_spec" | jq -cS 'if (keys) == ["data"] and (.data | type) == "object" then .data else . end')
  fi
  if [ -n "$target" ] && [ "$target" != "null" ]; then
    if [ "$setting" = true ]; then
      new_spec=$(printf '%s' "$target" | jq -cS '.spec.data | walk(if type == "object" then with_entries(select(.value != null)) else . end)')
    else
      new_spec=$(printf '%s' "$target" | jq -cS '.spec | walk(if type == "object" then with_entries(select(.value != null)) else . end)')
    fi
    migrated_uid=$(printf '%s' "$target" | jq -r '.metadata.annotations."w7panel.com/migrated-from-uid" // ""')
    if [ "$migrated_uid" = "$old_uid" ]; then
      migrated_hash=$(printf '%s' "$target" | jq -r '.metadata.annotations."w7panel.com/migrated-spec-sha256" // ""')
      [ "$migrated_hash" = "$old_hash" ] || { echo "old source changed after migration: $old_resource/$old_name" >&2; exit 1; }
      # The new object is live and may have changed after its initial verified copy.
      return 0
    fi
    if [ "$expected" != "$new_spec" ]; then
      echo "conflicting data: $old_resource/$name -> $new_resource/$name" >&2
      exit 1
    fi
    echo "claim identical $new_resource/$name"
    existing=true
  else
    existing=false
  fi

  if [ "$existing" = false ]; then
    echo "copy $old_resource/$name -> $new_resource/$name"
    payload=$(printf '%s' "$old" | jq \
    --arg group "$new_group" --arg version "$version" --arg name "$name" --argjson setting "$setting" '
      .apiVersion = ($group + "/" + $version)
      | .metadata.name = $name
      | if .metadata.finalizers then
          .metadata.finalizers |= map(
            if startswith("w7panel.w7.com/") then sub("^w7panel\\.w7\\.com/"; "w7panel.com/")
            elif startswith("privatedns.w7panel.w7.com/") then sub("^privatedns\\.w7panel\\.w7\\.com/"; "privatedns.w7panel.com/")
            else . end)
        else . end
      | if $setting then .kind = "Setting" | .spec = {data: (if (.spec | keys) == ["data"] and (.spec.data | type) == "object" then .spec.data else .spec end)} else . end
      | del(.metadata.uid, .metadata.resourceVersion, .metadata.generation,
            .metadata.creationTimestamp, .metadata.managedFields,
            .metadata.selfLink, .metadata.deletionTimestamp,
            .metadata.annotations."kubectl.kubernetes.io/last-applied-configuration", .status)
    ')
    if [ -n "$namespace" ]; then
      printf '%s' "$payload" | $KUBECTL apply -n "$namespace" -f - >/dev/null
    else
      printf '%s' "$payload" | $KUBECTL apply -f - >/dev/null
    fi
  fi
  if [ "$setting" = true ]; then
    check=$($KUBECTL get "$new_resource" "$name" -o json | jq -cS '.spec.data | walk(if type == "object" then with_entries(select(.value != null)) else . end)')
  elif [ -n "$namespace" ]; then
    check=$($KUBECTL get "$new_resource" "$name" -n "$namespace" -o json | jq -cS '.spec | walk(if type == "object" then with_entries(select(.value != null)) else . end)')
  else
    check=$($KUBECTL get "$new_resource" "$name" -o json | jq -cS '.spec | walk(if type == "object" then with_entries(select(.value != null)) else . end)')
  fi
  if [ "$check" != "$expected" ]; then
    echo "verification failed: $new_resource/$name" >&2
    exit 1
  fi
  status=$(printf '%s' "$old" | jq -c '.status // empty')
  if [ -n "$status" ] && [ "$setting" = false ]; then
    status_flag=
    case "$new_resource" in
      sites.*|privatedns.*) status_flag=--subresource=status ;;
    esac
    if [ -n "$namespace" ]; then
      $KUBECTL patch "$new_resource" "$name" -n "$namespace" $status_flag --type=merge -p "{\"status\":$status}" >/dev/null
    else
      $KUBECTL patch "$new_resource" "$name" $status_flag --type=merge -p "{\"status\":$status}" >/dev/null
    fi
  fi
  if [ -n "$namespace" ]; then
    $KUBECTL annotate "$new_resource" "$name" -n "$namespace" "w7panel.com/migrated-from-uid=$old_uid" "w7panel.com/migrated-spec-sha256=$old_hash" --overwrite >/dev/null
  else
    $KUBECTL annotate "$new_resource" "$name" "w7panel.com/migrated-from-uid=$old_uid" "w7panel.com/migrated-spec-sha256=$old_hash" --overwrite >/dev/null
  fi
}

copy_resource() {
  resource=$1
  scope=$2
  old_resource="$resource.$old_group"
  new_resource="$resource.$new_group"
  $KUBECTL get crd "$old_resource" >/dev/null 2>&1 || return 0
  $KUBECTL get crd "$new_resource" >/dev/null
  if [ "$scope" = namespaced ]; then
    records=$($KUBECTL get "$old_resource" -A -o json | jq -r '.items[] | [.metadata.namespace,.metadata.name] | @tsv')
  else
    records=$($KUBECTL get "$old_resource" -o json | jq -r '.items[] | ["-",.metadata.name] | @tsv')
  fi
  printf '%s\n' "$records" | while IFS="$(printf '\t')" read -r namespace name; do
    [ -n "$name" ] || continue
    [ "$namespace" = '-' ] && namespace=
    copy_object "$old_resource" "$new_resource" "$name" "$name" "$namespace" false
  done
}

copy_settings() {
  resource=$1
  old_resource="$resource.$old_group"
  $KUBECTL get crd "$old_resource" >/dev/null 2>&1 || return 0
  records=$($KUBECTL get "$old_resource" -o json | jq -r '.items[].metadata.name')
  for old_name in $records; do
    case "$resource/$old_name" in
      domainparseconfigs/domain-parse) name=domain-parse ;;
      loginconfigs/default) name=loginconfigs ;;
      *) name="$resource-$old_name" ;;
    esac
    [ ${#name} -le 253 ] || { echo "setting name too long: $name" >&2; exit 1; }
    copy_object "$old_resource" "settings.$new_group" "$old_name" "$name" "" true
  done
}

rebind_microapp_owners() {
  $KUBECTL get crd "microapps.$old_group" >/dev/null 2>&1 || return 0
  records=$($KUBECTL get "microapps.$new_group" -A -o json | jq -r '.items[] | select(any(.metadata.ownerReferences[]?; .apiVersion == "w7panel.w7.com/v1alpha1" and .kind == "AppGroup")) | [.metadata.namespace,.metadata.name] | @tsv')
  printf '%s\n' "$records" | while IFS="$(printf '\t')" read -r namespace name; do
    [ -n "$name" ] || continue
    object=$($KUBECTL get "microapps.$new_group" "$name" -n "$namespace" -o json)
    owners=$(printf '%s' "$object" | jq -r '.metadata.ownerReferences[] | select(.apiVersion == "w7panel.w7.com/v1alpha1" and .kind == "AppGroup") | .name')
    for owner in $owners; do
      owner_uid=$($KUBECTL get "appgroups.$new_group" "$owner" -n "$namespace" -o json | jq -r '.metadata.uid')
      [ -n "$owner_uid" ] && [ "$owner_uid" != null ] || { echo "missing AppGroup owner: $namespace/$owner" >&2; exit 1; }
      object=$(printf '%s' "$object" | jq --arg owner "$owner" --arg uid "$owner_uid" --arg api "$new_group/$version" '
        .metadata.ownerReferences |= map(if .apiVersion == "w7panel.w7.com/v1alpha1" and .kind == "AppGroup" and .name == $owner then .apiVersion = $api | .uid = $uid else . end)')
    done
    patch=$(printf '%s' "$object" | jq -c '{metadata: {ownerReferences: .metadata.ownerReferences}}')
    $KUBECTL patch "microapps.$new_group" "$name" -n "$namespace" --type=merge -p "$patch" >/dev/null
  done
}

# AppGroup precedes MicroApp because MicroApp owner references must be rebound.
copy_resource appgroups namespaced
for resource in apiclients buildimages gpuclasses microapps microappsettings oidcclients permissions privatedns sites users; do
  case "$resource" in
    apiclients|buildimages|gpuclasses|microapps|microappsettings|oidcclients) scope=namespaced ;;
    *) scope=cluster ;;
  esac
  copy_resource "$resource" "$scope"
done
rebind_microapp_owners
for resource in domainparseconfigs loginconfigs k3kconfigs k3sconfigs oversellingconfigs; do
  copy_settings "$resource"
done

# Earlier migrations wrapped K3s/K3k data twice; preserve the current values while flattening.
$KUBECTL get settings.$new_group -o json | jq -c '.items[] | select((.metadata.name | test("^k3[sk]configs-")) and ((.spec.data | keys) == ["data"]) and ((.spec.data.data | type) == "object"))' |
  while IFS= read -r setting; do
    name=$(printf '%s' "$setting" | jq -r '.metadata.name')
    patch=$(printf '%s' "$setting" | jq -c '[{"op":"test","path":"/metadata/resourceVersion","value":.metadata.resourceVersion},{"op":"replace","path":"/spec/data","value":.spec.data.data}]')
    $KUBECTL patch settings.$new_group "$name" --type=json -p "$patch" >/dev/null
  done
