#!/bin/sh
set -eu

crd="$KO_DATA_PATH/crds/w7panel.com_jobgroups.yaml"
if ! kubectl get crd jobgroups.w7panel.com -o name >/dev/null 2>&1; then
  kubectl apply -f "$crd" --server-side --force-conflicts
  kubectl apply -f "$KO_DATA_PATH/yaml/jobgroup/image-build.yaml" --server-side --force-conflicts
  exit 0
fi

groups=$(kubectl get jobgroups.w7panel.com -A -o json)
legacy=$(printf '%s' "$groups" | jq -r '.items[] | select(.spec.resourceLimits | type == "array") | [.metadata.namespace, .metadata.name] | @tsv')
if printf '%s' "$groups" | jq -e '.items[] | select(.metadata.namespace == "default" and .metadata.name == "image-build" and (.spec.resourceLimits | type == "array"))' >/dev/null; then
  hook="${DEPLOYMENT_NAME:?DEPLOYMENT_NAME is required for image-build upgrade}-webhook-jobs"
  expression=$(kubectl get mutatingwebhookconfiguration "$hook" -o json | jq -er '.webhooks[0].matchConditions[0].expression')
  restore=$(jq -cn --arg expression "$expression" '[{op:"replace",path:"/webhooks/0/matchConditions/0/expression",value:$expression}]')
  skip=$(jq -cn --arg expression "($expression) && !(request.operation == \"UPDATE\" && request.name == \"image-build\")" '[{op:"replace",path:"/webhooks/0/matchConditions/0/expression",value:$expression}]')
  kubectl patch mutatingwebhookconfiguration "$hook" --type=json -p "$skip"
  trap 'kubectl patch mutatingwebhookconfiguration "$hook" --type=json -p "$restore"' EXIT
fi
printf '%s\n' "$legacy" |
  while IFS="$(printf '\t')" read -r namespace name; do
    [ -n "$name" ] || continue
    kubectl -n "$namespace" patch jobgroups.w7panel.com "$name" --type=merge -p '{"spec":{"resourceLimits":null}}'
  done

kubectl apply -f "$crd" --server-side --force-conflicts
disabled=$(printf '%s' "$groups" | jq -r '.items[] | select(.spec.queueingEnabled == false) | [.metadata.namespace, .metadata.name] | @tsv')
printf '%s\n' "$disabled" |
  while IFS="$(printf '\t')" read -r namespace name; do
    [ -n "$name" ] || continue
    kubectl -n "$namespace" patch jobgroups.w7panel.com "$name" --type=merge -p '{"spec":{"queueingStrategy":"Disabled"}}'
  done
if kubectl get jobgroups.w7panel.com image-build -n default >/dev/null 2>&1; then
  kubectl patch jobgroups.w7panel.com image-build -n default --subresource=status --type=merge -p '{"status":{"resources":null}}'
fi
kubectl apply -f "$KO_DATA_PATH/yaml/jobgroup/image-build.yaml" --server-side --force-conflicts
if [ -n "${restore:-}" ]; then
  kubectl patch mutatingwebhookconfiguration "$hook" --type=json -p "$restore"
  trap - EXIT
fi
