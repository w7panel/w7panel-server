#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
test_dir=$(mktemp -d)
trap 'rm -rf "$test_dir"' EXIT
cat > "$test_dir/kubectl" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >> "$MOCK_LOG"
case "$*" in
  'get jobgroups.w7panel.com image-build -n default -o json')
    [ "${MOCK_NO_OLD:-}" = 1 ] && exit 1
    printf '%s\n' '{"spec":{"queueingStrategy":"StrictFIFO","resourceLimits":{"coveredResources":["pods"],"resources":{"pods":"2"}}}}' ;;
  'get appgroups.w7panel.com image-build -n default')
    [ "${MOCK_EXISTING:-}" = 1 ] || exit 1 ;;
  'get appgroups.w7panel.com image-build -n default -o json')
    printf '%s\n' '{"metadata":{"labels":{"w7panel.com/resource-type":"batch"}}}' ;;
  'get jobs,cronjobs,deployments,statefulsets,daemonsets,services,ingresses,configmaps,secrets,pvc -n default -o json')
    printf '%s\n' '{"items":[{"kind":"Job","metadata":{"name":"build","annotations":{"w7panel.com/jobgroup":"image-build"}}}]}' ;;
esac
EOF
chmod +x "$test_dir/kubectl"
export MOCK_LOG="$test_dir/calls"
export KO_DATA_PATH="$script_dir/.."
PATH="$test_dir:$PATH" sh "$script_dir/migrate-image-build-appgroup.sh"
grep -q 'create -f .*/yaml/jobgroup/image-build.yaml' "$MOCK_LOG"
grep -q 'patch appgroups.w7panel.com image-build .*pods.*2' "$MOCK_LOG"
grep -q 'annotate Job build -n default w7panel.com/appgroup=image-build' "$MOCK_LOG"
grep -q 'delete jobgroups.w7panel.com image-build' "$MOCK_LOG"

export MOCK_EXISTING=1 MOCK_NO_OLD=1 MOCK_LOG="$test_dir/existing-calls"
PATH="$test_dir:$PATH" sh "$script_dir/migrate-image-build-appgroup.sh"
grep -q 'get appgroups.w7panel.com image-build -n default -o json' "$MOCK_LOG"
! grep -Eq 'create|patch|annotate|delete' "$MOCK_LOG"
