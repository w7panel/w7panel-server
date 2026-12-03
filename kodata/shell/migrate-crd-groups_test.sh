#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
test_dir=$(mktemp -d)
trap 'rm -rf "$test_dir"' EXIT

cat > "$test_dir/kubectl" <<'EOF'
#!/bin/sh
set -eu
case "$1" in
  get)
    if [ "$2" = crd ]; then
      [ "$3" = "$MOCK_OLD" ] || [ "$3" = "$MOCK_NEW" ] && exit 0
      [ "$3" = "$MOCK_MIDDLE_RESOURCE" ] && [ "$MOCK_MIDDLE" = 1 ] && exit 0
      exit 1
    fi
    if [ "$2" = "$MOCK_OLD" ]; then
      case "$3" in
        -A|-n) printf '%s\n' '{"items":[{"metadata":{"namespace":"default","name":"deleted-app"}}]}' ;;
        deleted-app) printf '{"apiVersion":"old/v1alpha1","kind":"%s","metadata":{"namespace":"default","name":"deleted-app"},"spec":{}}\n' "$MOCK_KIND" ;;
      esac
      exit 0
    fi
    exit 1
    ;;
  patch|delete) printf '%s\n' "$1" >> "$MOCK_LOG" ;;
  apply) cat >/dev/null; printf '%s\n' apply >> "$MOCK_LOG" ;;
esac
EOF
chmod +x "$test_dir/kubectl"

for script in upgrade.sh k3k-agent-upgrade.sh; do
  rg -q 'migrate-legacy-crds.sh' "$script_dir/$script"
done
awk '/sh .*migrate-panel-crds.sh/{panel=NR} /sh .*migrate-crd-groups.sh/{legacy=NR} /sh .*migrate-addon-installs.sh/{addon=NR} END {exit !(panel && legacy && addon && panel < legacy && legacy < addon)}' "$script_dir/migrate-legacy-crds.sh"

for resource in appgroups microapps; do
  case "$resource" in
    appgroups) old=appgroups.appgroup.w7.cc; kind=AppGroup ;;
    microapps) old=microapps.microapp.w7.cc; kind=MicroApp ;;
  esac
  for middle in 1 0; do
    : > "$test_dir/events"
    MOCK_OLD="$old" MOCK_NEW="$resource.w7panel.com" \
      MOCK_MIDDLE_RESOURCE="$resource.w7panel.w7.com" MOCK_MIDDLE="$middle" \
      MOCK_KIND="$kind" MOCK_LOG="$test_dir/events" KUBECTL="$test_dir/kubectl" \
      sh "$script_dir/migrate-crd-groups.sh" >/dev/null
    if [ "$middle" = 1 ]; then
      [ "$(cat "$test_dir/events")" = "patch
delete" ]
    else
      [ "$(cat "$test_dir/events")" = "apply
patch
delete" ]
    fi
  done
done
