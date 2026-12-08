#!/bin/sh
set -eu

crd="$KO_DATA_PATH/crds/w7panel.com_jobgroups.yaml"
image_build="$KO_DATA_PATH/yaml/jobgroup/image-build.yaml"

if kubectl get crd jobgroups.w7panel.com -o name >/dev/null 2>&1; then
  schema_type=$(kubectl get crd jobgroups.w7panel.com -o jsonpath='{.spec.versions[0].schema.openAPIV3Schema.properties.spec.properties.resourceLimits.type}')
  if [ "$schema_type" != object ] && kubectl get jobgroups.w7panel.com image-build -n default >/dev/null 2>&1; then
    hook="${DEPLOYMENT_NAME:?DEPLOYMENT_NAME is required for image-build upgrade}-webhook-jobs"
    expression=$(kubectl get mutatingwebhookconfiguration "$hook" -o json | jq -er '.webhooks[0].matchConditions[0].expression')
    restore=$(jq -cn --arg expression "$expression" '[{op:"replace",path:"/webhooks/0/matchConditions/0/expression",value:$expression}]')
    skip=$(jq -cn --arg expression "($expression) && !(request.resource.group == \"w7panel.com\" && request.resource.resource == \"jobgroups\" && request.namespace == \"default\" && request.name == \"image-build\")" '[{op:"replace",path:"/webhooks/0/matchConditions/0/expression",value:$expression}]')
    kubectl patch mutatingwebhookconfiguration "$hook" --type=json -p "$skip"
    trap 'kubectl patch mutatingwebhookconfiguration "$hook" --type=json -p "$restore"' EXIT
    kubectl patch jobgroups.w7panel.com image-build -n default --type=merge -p '{"metadata":{"finalizers":null}}'
    kubectl delete jobgroups.w7panel.com image-build -n default --wait=true --timeout=60s
    kubectl patch mutatingwebhookconfiguration "$hook" --type=json -p "$restore"
    trap - EXIT
  fi
fi

kubectl apply -f "$crd" --server-side --force-conflicts
kubectl apply -f "$image_build" --server-side --force-conflicts
