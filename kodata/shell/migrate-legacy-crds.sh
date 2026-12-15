#!/bin/sh
set -eu

KUBECTL=${KUBECTL:-kubectl}
marker=w7panel.com/legacy-crd-migration-complete
microapp_marker=w7panel.com/microapp-metadata-migration-complete
metadata_marker=w7panel.com/appgroup-metadata-migration-complete
# TODO：下个大版本随 migrate-zpk-runtime-rbac.sh 一并删除 runtime_marker 和对应迁移步骤。
runtime_marker=w7panel.com/zpk-runtime-rbac-migration-complete
crd=appgroups.w7panel.com

crd_json=$("$KUBECTL" get crd "$crd" -o json)
annotations=$(printf '%s' "$crd_json" | jq -ce '.metadata.annotations // {}')
has_marker() {
  printf '%s' "$annotations" | jq -e --arg marker "$1" '.[$marker] == "true"' >/dev/null
}

completed=false
if has_marker "$marker"; then
  completed=true
  export LEGACY_CRD_MIGRATION_COMPLETED=true
fi

sh "$KO_DATA_PATH/shell/migrate-panel-crds.sh"
sh "$KO_DATA_PATH/shell/migrate-crd-groups.sh"
# Existing clusters may already have the API migration marker. Do not replay
# retained legacy values after the panel starts updating the new keys.
if ! has_marker "$metadata_marker"; then
  sh "$KO_DATA_PATH/shell/migrate-appgroup-metadata.sh" --apply
  "$KUBECTL" annotate crd "$crd" "$metadata_marker=true" --overwrite >/dev/null
fi
if ! has_marker "$microapp_marker"; then
  sh "$KO_DATA_PATH/shell/migrate-appgroup-metadata.sh" --microapps --apply
  "$KUBECTL" annotate crd "$crd" "$microapp_marker=true" --overwrite >/dev/null
fi
sh "$KO_DATA_PATH/shell/migrate-addon-crds.sh" --apply
if ! has_marker "$runtime_marker"; then
  sh "$KO_DATA_PATH/shell/migrate-zpk-runtime-rbac.sh" --apply
  "$KUBECTL" annotate crd "$crd" "$runtime_marker=true" --overwrite >/dev/null
fi
[ "$completed" = false ] || exit 0
"$KUBECTL" annotate crd "$crd" "$marker=true" --overwrite >/dev/null
