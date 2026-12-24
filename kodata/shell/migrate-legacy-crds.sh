#!/bin/sh
set -eu

KUBECTL=${KUBECTL:-kubectl}
marker=w7panel.com/legacy-crd-migration-complete
microapp_marker=w7panel.com/microapp-metadata-migration-complete
gateway_marker=w7panel.com/gateway-metadata-migration-complete
metadata_marker=w7panel.com/appgroup-metadata-migration-complete
annotations_marker=w7panel.com/application-annotations-migration-complete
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
if ! has_marker "$gateway_marker"; then
  # Higress is optional. Leave the step pending if it is installed later.
  gateway_crd=$("$KUBECTL" get crd wasmplugins.extensions.higress.io --ignore-not-found -o name)
  if [ -n "$gateway_crd" ]; then
    sh "$KO_DATA_PATH/shell/migrate-appgroup-metadata.sh" --gateway -n higress-system --apply
    "$KUBECTL" annotate crd "$crd" "$gateway_marker=true" --overwrite >/dev/null
  fi
fi
if ! has_marker "$annotations_marker"; then
  sh "$KO_DATA_PATH/shell/migrate-appgroup-metadata.sh" --annotations --apply
  "$KUBECTL" annotate crd "$crd" "$annotations_marker=true" --overwrite >/dev/null
fi
sh "$KO_DATA_PATH/shell/migrate-addon-crds.sh" --apply
[ "$completed" = false ] || exit 0
"$KUBECTL" annotate crd "$crd" "$marker=true" --overwrite >/dev/null
