#!/bin/sh
set -eu

KUBECTL=${KUBECTL:-kubectl}
marker=w7panel.com/legacy-crd-migration-complete
crd=appgroups.w7panel.com

completed=false
if $KUBECTL get crd "$crd" -o json | jq -e --arg marker "$marker" '.metadata.annotations[$marker] == "true"' >/dev/null; then
  completed=true
  export LEGACY_CRD_MIGRATION_COMPLETED=true
fi

sh "$KO_DATA_PATH/shell/migrate-panel-crds.sh"
sh "$KO_DATA_PATH/shell/migrate-crd-groups.sh"
sh "$KO_DATA_PATH/shell/migrate-addon-crds.sh" --apply
[ "$completed" = false ] || exit 0
$KUBECTL annotate crd "$crd" "$marker=true" --overwrite >/dev/null
