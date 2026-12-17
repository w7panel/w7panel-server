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
      if [ "$3" = "$MOCK_OLD" ] || [ "$3" = "$MOCK_NEW" ]; then exit 0; fi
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
    if [ "$2" = "$MOCK_NEW" ]; then
      case "$*" in *--ignore-not-found*) ;; *) exit 1 ;; esac
      case "$MOCK_NEW_EXISTS" in
        1) echo '{"metadata":{}}' ;;
        error) exit 1 ;;
      esac
      exit 0
    fi
    exit 1
    ;;
  apply) cat >/dev/null; printf '%s\n' apply >> "$MOCK_LOG" ;;
  patch|delete) printf '%s\n' "$1" >> "$MOCK_LOG" ;;
esac
EOF
chmod +x "$test_dir/kubectl"

for script in upgrade.sh k3k-agent-upgrade.sh; do
  rg -q 'migrate-appgroup-layout.sh' "$script_dir/$script"
done
rg -q 'migrate-legacy-crds.sh' "$script_dir/migrate-appgroup-layout.sh"
awk '/sh .*migrate-panel-crds.sh/{panel=NR} /sh .*migrate-crd-groups.sh/{legacy=NR} /sh .*migrate-addon-crds.sh/{addon=NR} END {exit !(panel && legacy && addon && panel < legacy && legacy < addon)}' "$script_dir/migrate-legacy-crds.sh"

for resource in appgroups microapps; do
  case "$resource" in
    appgroups) old=appgroups.appgroup.w7.cc; kind=AppGroup ;;
    microapps) old=microapps.microapp.w7.cc; kind=MicroApp ;;
  esac
  for scenario in middle target completed migrate error; do
    middle=0
    new_exists=0
    completed=false
    case "$scenario" in
      middle) middle=1 ;;
      target) new_exists=1 ;;
      completed) completed=true ;;
      error) new_exists=error ;;
    esac
    result=0
    : > "$test_dir/events"
    MOCK_OLD="$old" MOCK_NEW="$resource.w7panel.com" \
      MOCK_MIDDLE_RESOURCE="$resource.w7panel.w7.com" MOCK_MIDDLE="$middle" \
      MOCK_NEW_EXISTS="$new_exists" MOCK_KIND="$kind" MOCK_LOG="$test_dir/events" \
      LEGACY_CRD_MIGRATION_COMPLETED="$completed" KUBECTL="$test_dir/kubectl" \
      sh "$script_dir/migrate-crd-groups.sh" >/dev/null 2>"$test_dir/error" || result=$?
    case "$scenario" in
      error) [ "$result" != 0 ] ;;
      *) [ "$result" = 0 ] ;;
    esac
    if [ "$scenario" = migrate ]; then
      [ "$(cat "$test_dir/events")" = apply ]
    else
      [ ! -s "$test_dir/events" ]
    fi
  done
done
