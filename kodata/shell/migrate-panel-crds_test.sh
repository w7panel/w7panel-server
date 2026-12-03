#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
test_dir=$(mktemp -d)
trap 'rm -rf "$test_dir"' EXIT

cat > "$test_dir/kubectl" <<'EOF'
#!/bin/sh
set -eu
case "$1/$2/$3" in
  get/crd/appgroups.w7panel.w7.com|get/crd/appgroups.w7panel.com) exit 0 ;;
  get/crd/*) exit 1 ;;
  get/appgroups.w7panel.w7.com/-A)
    echo '{"items":[{"metadata":{"namespace":"default","name":"demo"}}]}' ;;
  get/appgroups.w7panel.w7.com/demo)
    echo '{"apiVersion":"w7panel.w7.com/v1alpha1","kind":"AppGroup","metadata":{"uid":"old-uid","namespace":"default","name":"demo"},"spec":{"title":"old"}}' ;;
  get/appgroups.w7panel.com/demo)
    [ "$MOCK_TARGET" = 1 ] && echo '{"apiVersion":"w7panel.com/v1alpha1","kind":"AppGroup","metadata":{"namespace":"default","name":"demo"},"spec":{"title":"current"}}'
    exit 0 ;;
  get/settings.w7panel.com/-o) echo '{"items":[]}' ;;
  *)
    case "$1" in
      apply|patch|annotate|delete) echo "$1" >> "$MOCK_LOG" ;;
    esac
    ;;
esac
EOF
chmod +x "$test_dir/kubectl"

for target in 1 0; do
  : > "$test_dir/events"
  completed=false
  [ "$target" = 1 ] || completed=true
  MOCK_TARGET="$target" MOCK_LOG="$test_dir/events" \
    LEGACY_CRD_MIGRATION_COMPLETED="$completed" KUBECTL="$test_dir/kubectl" \
    sh "$script_dir/migrate-panel-crds.sh" >/dev/null
  [ ! -s "$test_dir/events" ]
done
