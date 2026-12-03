#!/bin/sh
set -eu

old_bootstrap=bootstrapinstallations.w7panel.w7.com
new_bootstrap=bootstrapinstalls.addon.w7panel.com
old_install=zpkinstalls.w7panel.w7.com
new_install=installs.addon.w7panel.com
migrating=addon.w7panel.com/migrating
source_uid=addon.w7panel.com/migrated-from

old_present=$(kubectl get crd "$old_bootstrap" --ignore-not-found -o name)
if [ -n "$old_present" ]; then
  objects=$(kubectl get "$old_bootstrap" -o json)
  printf '%s\n' "$objects" | jq -c '.items[]' | while IFS= read -r old; do
    name=$(printf '%s' "$old" | jq -r '.metadata.name')
    old_uid=$(printf '%s' "$old" | jq -r '.metadata.uid')
    spec=$(printf '%s' "$old" | jq -Sc '.spec')
    printf '%s' "$old" | jq -e '(.metadata.finalizers // []) | all(. == "w7.cc/installation-uninstall")' >/dev/null || { echo "BootstrapInstall $name 存在其他 finalizer，停止迁移" >&2; exit 1; }
    if kubectl get "$new_bootstrap" "$name" >/dev/null 2>&1; then
      current=$(kubectl get "$new_bootstrap" "$name" -o json)
      [ "$(printf '%s' "$current" | jq -Sc '.spec | del(.disabled)')" = "$(printf '%s' "$spec" | jq -Sc 'del(.disabled)')" ] || { echo "BootstrapInstall $name 配置冲突，停止迁移" >&2; exit 1; }
      current_source=$(printf '%s' "$current" | jq -r --arg key "$source_uid" '.metadata.annotations[$key] // ""')
      if [ "$current_source" != "$old_uid" ]; then
        new_uid=$(printf '%s' "$current" | jq -r '.metadata.uid')
        release=$(printf '%s' "$old" | jq -r '.spec.target.releaseName')
        namespace=$(printf '%s' "$old" | jq -r '.spec.target.namespace')
        group=$(kubectl get appgroups.w7panel.com "$release" -n "$namespace" -o json --ignore-not-found)
        [ -n "$current_source" ] && [ "$(printf '%s' "$old" | jq -r '.status.phase // ""')" = Ready ] \
          && [ "$(printf '%s' "$current" | jq -r '.status.phase // ""')" = Ready ] \
          && [ -n "$group" ] \
          && [ "$(printf '%s' "$group" | jq -r '.metadata.annotations["w7.cc/bootstrap-owner"] // ""')" = "bootstrapinstallation/$new_uid" ] \
          || { echo "BootstrapInstall $name 已存在且来源不同，停止迁移" >&2; exit 1; }
        # A legacy upgrade can recreate a Ready source after its first migration.
        kubectl annotate "$new_bootstrap" "$name" "$source_uid=$old_uid" --overwrite >/dev/null
      fi
    else
      printf '%s' "$old" | jq --arg marker "$migrating" --arg source "$source_uid" '{apiVersion:"addon.w7panel.com/v1alpha1",kind:"BootstrapInstall",metadata:{name:.metadata.name,labels:(.metadata.labels // {}),annotations:((.metadata.annotations // {}) + {($marker):"true",($source):.metadata.uid})},spec:.spec}' | kubectl create -f - >/dev/null
    fi
    new_uid=$(kubectl get "$new_bootstrap" "$name" -o jsonpath='{.metadata.uid}')
    release=$(printf '%s' "$old" | jq -r '.spec.target.releaseName')
    namespace=$(printf '%s' "$old" | jq -r '.spec.target.namespace')
    group=$(kubectl get appgroups.w7panel.com "$release" -n "$namespace" -o json --ignore-not-found)
    if [ -n "$group" ]; then
      owner=$(printf '%s' "$group" | jq -r '.metadata.annotations["w7.cc/bootstrap-owner"] // ""')
      case "$owner" in
        "bootstrapinstallation/$old_uid"|"bootstrapinstallation/$new_uid") ;;
        *) echo "AppGroup $namespace/$release 归属冲突，停止迁移" >&2; exit 1 ;;
      esac
      kubectl annotate appgroups.w7panel.com "$release" -n "$namespace" "w7.cc/bootstrap-owner=bootstrapinstallation/$new_uid" --overwrite >/dev/null
    fi
    status=$(printf '%s' "$old" | jq -c '{status:(.status // {})}')
    kubectl patch "$new_bootstrap" "$name" --subresource=status --type=merge -p "$status" >/dev/null
    kubectl patch "$old_bootstrap" "$name" --type=merge -p '{"metadata":{"finalizers":[]}}' >/dev/null
    kubectl delete "$old_bootstrap" "$name" --wait=true >/dev/null
    kubectl annotate "$new_bootstrap" "$name" "$migrating-" >/dev/null
  done
  [ "$(kubectl get "$old_bootstrap" -o json | jq '.items | length')" -eq 0 ] || exit 1
  kubectl get "$new_bootstrap" -o json | jq -r --arg marker "$migrating" --arg source "$source_uid" '.items[] | select(.metadata.annotations[$marker] == "true" and .metadata.annotations[$source] != null) | .metadata.name' | while IFS= read -r name; do
    kubectl annotate "$new_bootstrap" "$name" "$migrating-" >/dev/null
  done
  kubectl delete crd "$old_bootstrap" >/dev/null
fi

old_present=$(kubectl get crd "$old_install" --ignore-not-found -o name)
if [ -n "$old_present" ]; then
  objects=$(kubectl get "$old_install" -A -o json)
  printf '%s\n' "$objects" | jq -c '.items[]' | while IFS= read -r old; do
    name=$(printf '%s' "$old" | jq -r '.metadata.name')
    namespace=$(printf '%s' "$old" | jq -r '.metadata.namespace')
    spec=$(printf '%s' "$old" | jq -Sc '.spec')
    printf '%s' "$old" | jq -e '(.metadata.finalizers // []) | length == 0' >/dev/null || { echo "ZpkInstall $namespace/$name 存在 finalizer，停止迁移" >&2; exit 1; }
    spec_namespace=$(printf '%s' "$old" | jq -r '.spec.namespace // ""')
    [ -z "$spec_namespace" ] || [ "$spec_namespace" = "$namespace" ] || { echo "旧 ZpkInstall $namespace/$name 的 spec.namespace 不一致，停止迁移" >&2; exit 1; }
    phase=$(printf '%s' "$old" | jq -r '.status.phase // "Pending"')
    [ "$phase" != Running ] || { echo "旧 ZpkInstall $namespace/$name 仍在运行，停止迁移并等待其结束" >&2; exit 1; }
    if kubectl get "$new_install" "$name" -n "$namespace" >/dev/null 2>&1; then
      current=$(kubectl get "$new_install" "$name" -n "$namespace" -o json)
      [ "$(printf '%s' "$current" | jq -r --arg key "$source_uid" '.metadata.annotations[$key] // ""')" = "$(printf '%s' "$old" | jq -r '.metadata.uid')" ] || { echo "Install $namespace/$name 已存在且来源不同，停止迁移" >&2; exit 1; }
      [ "$(printf '%s' "$current" | jq -Sc '.spec | del(.disabled)')" = "$(printf '%s' "$spec" | jq -Sc 'del(.disabled)')" ] || { echo "Install $namespace/$name 配置冲突，停止迁移" >&2; exit 1; }
    else
      printf '%s' "$old" | jq --arg marker "$migrating" --arg source "$source_uid" '{apiVersion:"addon.w7panel.com/v1alpha1",kind:"Install",metadata:{name:.metadata.name,namespace:.metadata.namespace,labels:(.metadata.labels // {}),annotations:((.metadata.annotations // {}) + {($marker):"true",($source):.metadata.uid})},spec:.spec}' | kubectl create -f - >/dev/null
    fi
    new_uid=$(kubectl get "$new_install" "$name" -n "$namespace" -o jsonpath='{.metadata.uid}')
    release=$(printf '%s' "$old" | jq -r '(.status.releaseName | select(. != null and . != "")) // .spec.releaseName')
    if [ "$phase" = Succeeded ]; then
      group=$(kubectl get appgroups.w7panel.com "$release" -n "$namespace" -o json --ignore-not-found)
      if [ -z "$group" ]; then
        phase=Pending
      else
        owner=$(printf '%s' "$group" | jq -r '.metadata.annotations["addon.w7panel.com/install-owner"] // ""')
        [ -z "$owner" ] || [ "$owner" = "$new_uid" ] || { echo "AppGroup $namespace/$release 归属冲突，停止迁移" >&2; exit 1; }
        kubectl annotate appgroups.w7panel.com "$release" -n "$namespace" "addon.w7panel.com/install-owner=$new_uid" --overwrite >/dev/null
      fi
    fi
    kubectl patch "$new_install" "$name" -n "$namespace" --subresource=status --type=merge -p "{\"status\":{\"phase\":\"$phase\",\"releaseName\":\"$release\",\"namespace\":\"$namespace\"}}" >/dev/null
    kubectl delete "$old_install" "$name" -n "$namespace" --wait=true >/dev/null
    kubectl annotate "$new_install" "$name" -n "$namespace" "$migrating-" >/dev/null
  done
  [ "$(kubectl get "$old_install" -A -o json | jq '.items | length')" -eq 0 ] || exit 1
  kubectl get "$new_install" -A -o json | jq -r --arg marker "$migrating" --arg source "$source_uid" '.items[] | select(.metadata.annotations[$marker] == "true" and .metadata.annotations[$source] != null) | [.metadata.namespace,.metadata.name] | @tsv' | while IFS="$(printf '\t')" read -r namespace name; do
    kubectl annotate "$new_install" "$name" -n "$namespace" "$migrating-" >/dev/null
  done
  kubectl delete crd "$old_install" >/dev/null
fi

old_present=$(kubectl get crd bootstrapprofiles.w7panel.w7.com --ignore-not-found -o name)
if [ -n "$old_present" ]; then
  [ "$(kubectl get bootstrapprofiles.w7panel.w7.com -o json | jq '.items | length')" -eq 0 ] || { echo 'bootstrapprofiles 仍有数据，停止清理' >&2; exit 1; }
  kubectl delete crd bootstrapprofiles.w7panel.w7.com >/dev/null
fi
