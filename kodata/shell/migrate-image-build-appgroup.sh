#!/bin/sh
set -eu

manifest="$KO_DATA_PATH/yaml/jobgroup/image-build.yaml"
old=$(kubectl get jobgroups.w7panel.com image-build -n default -o json 2>/dev/null || true)

if kubectl get appgroups.w7panel.com image-build -n default >/dev/null 2>&1; then
  kind=$(kubectl get appgroups.w7panel.com image-build -n default -o json | jq -r '.metadata.labels["w7panel.com/resource-type"] // ""')
  [ "$kind" = batch ] || { echo 'image-build AppGroup exists but is not batch' >&2; exit 1; }
else
  kubectl create -f "$manifest"
fi

if [ -n "$old" ]; then
  patch=$(printf '%s' "$old" | jq -c '{spec: {nodeLabels: .spec.nodeLabels, tolerations: .spec.tolerations, resourceLimits: .spec.resourceLimits, placementStrategy: .spec.placementStrategy, queueingStrategy: .spec.queueingStrategy} | with_entries(select(.value != null))}')
  kubectl patch appgroups.w7panel.com image-build -n default --type=merge -p "$patch"
  kubectl get jobs,cronjobs,deployments,statefulsets,daemonsets,services,ingresses,configmaps,secrets,pvc -n default -o json |
    jq -r '.items[] | select(.metadata.annotations["w7panel.com/jobgroup"] == "image-build") | [.kind, .metadata.name] | @tsv' |
    while IFS="$(printf '\t')" read -r kind name; do
      kubectl annotate "$kind" "$name" -n default w7panel.com/appgroup=image-build --overwrite
    done
  kubectl patch jobgroups.w7panel.com image-build -n default --type=merge -p '{"metadata":{"finalizers":null}}'
  kubectl delete jobgroups.w7panel.com image-build -n default --wait=true --timeout=60s
fi
