#!/bin/sh
set -eu

KUBECTL=${KUBECTL:-kubectl}
marker=w7panel.com/legacy-crd-migration-complete
crd=appgroups.w7panel.com

if $KUBECTL get crd "$crd" -o json | jq -e --arg marker "$marker" '.metadata.annotations[$marker] == "true"' >/dev/null; then
  echo 'Legacy CRD migration already completed'
  exit 0
fi

sh "$KO_DATA_PATH/shell/migrate-panel-crds.sh"
sh "$KO_DATA_PATH/shell/migrate-crd-groups.sh"
sh "$KO_DATA_PATH/shell/migrate-addon-installs.sh"
$KUBECTL annotate crd "$crd" "$marker=true" --overwrite >/dev/null
