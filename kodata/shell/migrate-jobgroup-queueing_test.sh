#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
test_dir=$(mktemp -d)
trap 'rm -rf "$test_dir"' EXIT
cat > "$test_dir/kubectl" <<'EOF'
#!/bin/sh
echo "$*" >> "$MOCK_LOG"
case "$1 $2" in
  'get crd') [ "$MOCK_SCHEMA" != absent ] || exit 1
    case "$*" in *properties.resources.type*) printf '%s' "$MOCK_NESTED";; *jsonpath*) printf '%s' "$MOCK_SCHEMA";; esac ;;
  'get jobgroups.w7panel.com')
    case "$*" in
      *'-A -o json'*)
        if [ -f "$MOCK_LOG.applied" ]; then
          echo '{"items":[{"metadata":{"namespace":"default","name":"batch","annotations":{"w7panel.com/legacy-resource-limits":"{\"cpu\":\"1\",\"memory\":\"1Gi\"}"}}}]}'
        else
          echo '{"items":[{"metadata":{"namespace":"default","name":"batch"},"spec":{"resourceLimits":{"cpu":"1","memory":"1Gi"}}}]}'
        fi ;;
      *) [ "$MOCK_EXISTS" = true ] ;;
    esac ;;
  'apply -f') : > "$MOCK_LOG.applied" ;;
  'get mutatingwebhookconfiguration') echo '{"webhooks":[{"matchConditions":[{"expression":"true"}]}]}' ;;
esac
EOF
chmod +x "$test_dir/kubectl"
export PATH="$test_dir:$PATH" KO_DATA_PATH="$test_dir" DEPLOYMENT_NAME=w7panel-offline
export MOCK_LOG="$test_dir/log" MOCK_EXISTS=true MOCK_SCHEMA=array MOCK_NESTED=''
mkdir -p "$test_dir/crds" "$test_dir/yaml/jobgroup"
sh "$script_dir/migrate-jobgroup-queueing.sh"
awk '/patch jobgroups.w7panel.com image-build/{patched=NR} /delete jobgroups.w7panel.com image-build/{deleted=NR} /apply -f .*jobgroups.yaml/{crd=NR} /apply -f .*image-build.yaml/{image=NR} END {exit !(patched && patched < deleted && deleted < crd && crd < image)}' "$MOCK_LOG"

: > "$MOCK_LOG"
rm -f "$MOCK_LOG.applied"
MOCK_SCHEMA=object; export MOCK_SCHEMA
sh "$script_dir/migrate-jobgroup-queueing.sh"
! grep -q 'delete jobgroups.w7panel.com' "$MOCK_LOG"
grep -q 'annotate jobgroups.w7panel.com batch' "$MOCK_LOG"
grep -q 'patch jobgroups.w7panel.com batch' "$MOCK_LOG"
grep -q 'coveredResources' "$MOCK_LOG"
awk '/patch mutatingwebhookconfiguration .*jobgroups/{skip=NR} /annotate jobgroups.w7panel.com batch/{annotate=NR} END {exit !(skip && skip < annotate)}' "$MOCK_LOG"
grep -q 'apply -f .*image-build.yaml' "$MOCK_LOG"
