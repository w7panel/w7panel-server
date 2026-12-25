#!/bin/sh
set -eu

KUBECTL=${KUBECTL:-kubectl}
marker=w7panel.com/legacy-crd-migration-complete
crd=appgroups.w7panel.com

crd_json=$("$KUBECTL" get crd "$crd" -o json)
completed=$(printf '%s' "$crd_json" | jq -r --arg marker "$marker" '.metadata.annotations[$marker] == "true"')
if [ "$completed" = true ]; then
  export LEGACY_CRD_MIGRATION_COMPLETED=true
fi

sh "$KO_DATA_PATH/shell/migrate-panel-crds.sh"
sh "$KO_DATA_PATH/shell/migrate-crd-groups.sh"
sh "$KO_DATA_PATH/shell/migrate-appgroup-metadata.sh" --all --apply
sh "$KO_DATA_PATH/shell/migrate-addon-crds.sh" --apply
[ "$completed" = false ] || exit 0
"$KUBECTL" annotate crd "$crd" "$marker=true" --overwrite >/dev/null
