#!/bin/sh
set -eu

crd="$KO_DATA_PATH/crds/w7panel.com_jobgroups.yaml"
if ! kubectl get crd jobgroups.w7panel.com -o name >/dev/null 2>&1; then
  kubectl apply -f "$crd" --server-side --force-conflicts
  exit 0
fi

groups=$(kubectl get jobgroups.w7panel.com -A -o json)
if printf '%s' "$groups" | jq -e '.items[] | select((.spec.resourceLimits // [] | length) > 1)' >/dev/null; then
  echo 'JobGroup with multiple resourceLimits found; migrate it before upgrading the CRD' >&2
  exit 1
fi

kubectl apply -f "$crd" --server-side --force-conflicts
printf '%s' "$groups" | jq -r '.items[] | select(.spec.queueingEnabled == false) | [.metadata.namespace, .metadata.name] | @tsv' |
  while IFS="$(printf '\t')" read -r namespace name; do
    kubectl -n "$namespace" patch jobgroups.w7panel.com "$name" --type=merge -p '{"spec":{"queueingStrategy":"Disabled"}}'
  done
