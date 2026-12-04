#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
test_dir=$(mktemp -d)
trap 'rm -rf "$test_dir"' EXIT
mkdir "$test_dir/shell"

cat > "$test_dir/kubectl" <<'EOF'
#!/bin/sh
set -eu
case "$1" in
  get)
    if [ -f "$MOCK_MARKER" ]; then
      echo '{"metadata":{"annotations":{"w7panel.com/legacy-crd-migration-complete":"true"}}}'
    else
      echo '{"metadata":{"annotations":{}}}'
    fi
    ;;
  annotate) touch "$MOCK_MARKER" ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$test_dir/kubectl"
for script in migrate-panel-crds migrate-crd-groups migrate-addon-crds; do
  cat > "$test_dir/shell/$script.sh" <<'EOF'
#!/bin/sh
if [ "$(basename "$0")" = migrate-addon-crds.sh ]; then
  [ "$#" -eq 1 ] && [ "$1" = --apply ]
fi
echo "$(basename "$0")" >> "$MOCK_LOG"
[ "$(basename "$0")" != "$MOCK_FAIL" ]
EOF
done

export KO_DATA_PATH="$test_dir" KUBECTL="$test_dir/kubectl"
export MOCK_MARKER="$test_dir/complete" MOCK_LOG="$test_dir/events"
MOCK_FAIL=migrate-crd-groups.sh; export MOCK_FAIL
if sh "$script_dir/migrate-legacy-crds.sh"; then
  echo 'failed migration was accepted' >&2
  exit 1
fi
[ ! -e "$MOCK_MARKER" ]

MOCK_FAIL=; export MOCK_FAIL
: > "$MOCK_LOG"
sh "$script_dir/migrate-legacy-crds.sh"
[ -e "$MOCK_MARKER" ]
[ "$(cat "$MOCK_LOG")" = 'migrate-panel-crds.sh
migrate-crd-groups.sh
migrate-addon-crds.sh' ]
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
[ "$(cat "$MOCK_LOG")" = 'migrate-panel-crds.sh
migrate-crd-groups.sh
migrate-addon-crds.sh
migrate-panel-crds.sh
migrate-crd-groups.sh
migrate-addon-crds.sh' ]

# A completed panel migration must still migrate legacy addon records. Failure
# must stop the upgrade instead of being hidden by the panel completion marker.
MOCK_FAIL=migrate-addon-crds.sh; export MOCK_FAIL
if sh "$script_dir/migrate-legacy-crds.sh"; then
  echo 'addon migration failure after panel completion was accepted' >&2
  exit 1
fi
