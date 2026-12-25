#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
test_dir=$(mktemp -d)
trap 'rm -rf "$test_dir"' EXIT
mkdir "$test_dir/shell"

cat > "$test_dir/kubectl" <<'EOF'
#!/bin/sh
set -eu
# This kubectl environment returns 404 during API discovery with a timeout flag.
case "$*" in *--request-timeout*) echo "API discovery: NotFound" >&2; exit 1 ;; esac
case "$1" in
  get)
    case "$2" in
      ingresses.networking.k8s.io)
        [ "$3" = -A ]
        echo annotations >> "$MOCK_LOG"
        [ "$MOCK_FAIL" != get-ingresses ] || exit 1
        if [ -e "$MOCK_INGRESS_PATCH" ]; then
          echo '{"items":[{"metadata":{"name":"site","namespace":"tenant","resourceVersion":"7","annotations":{"w7panel.com/tls-route":"passthrough","addon.w7panel.com/tls-route":"passthrough"}}}]}'
        else
          echo '{"items":[{"metadata":{"name":"site","namespace":"tenant","resourceVersion":"6","annotations":{"w7panel.com/tls-route":"passthrough"}}}]}'
        fi
        exit 0 ;;
      deployments.apps|statefulsets.apps|daemonsets.apps|jobs.batch|cronjobs.batch)
        [ "$3" = -A ]
        if [ "$2" = jobs.batch ] && [ "$4" = --selector=app ]; then
          echo job-labels >> "$MOCK_LOG"
          [ "$MOCK_FAIL" != read-job-labels ] || exit 1
          if [ ! -e "$MOCK_JOB_LABEL_PATCH" ]; then
            echo '{"items":[{"metadata":{"name":"manual","namespace":"tenant","resourceVersion":"12","labels":{"app":"web","w7.cc/job-source":"appgroup","w7.cc/group-name":"tenant.shop"}},"spec":{"suspend":true}}]}'
            exit 0
          fi
        fi
        if [ "$2" = deployments.apps ] && [ ! -e "$MOCK_ANNOTATIONS" ]; then
          echo '{"items":[{"metadata":{"name":"params","namespace":"tenant","resourceVersion":"9","annotations":{"w7.cc/start-params":"[]"}}}]}'
          exit 0
        fi
        if [ "$2" = deployments.apps ] && [ -e "$MOCK_ANNOTATIONS" ] && [ ! -e "$MOCK_WORKLOAD_FLAGS" ]; then
          echo workload-flags >> "$MOCK_LOG"
          [ "$MOCK_FAIL" != read-workload-flags ] || exit 1
          if [ ! -e "$MOCK_WORKLOAD_PATCH" ]; then
            echo '{"items":[{"metadata":{"name":"web","namespace":"tenant","resourceVersion":"8","annotations":{"addon.w7panel.com/deny-delete":"true"}}}]}'
            exit 0
          fi
        fi
        echo '{"items":[]}'
        exit 0 ;;
    esac
    if [ "$2" = crd ] && [ "$3" = wasmplugins.extensions.higress.io ]; then
      [ "$4 $5 $6" = "--ignore-not-found -o name" ]
      [ "$MOCK_FAIL" != get-gateway-crd ] || exit 1
      if [ -e "$MOCK_GATEWAY_CRD" ]; then echo "customresourcedefinition.apiextensions.k8s.io/$3"; fi
      exit 0
    fi
    if [ "$2" = wasmplugins.extensions.higress.io ]; then
      [ -e "$MOCK_GATEWAY_CRD" ] && [ "$3 $4" = "-n higress-system" ] || exit 1
      echo gateway >> "$MOCK_LOG"
      if [ -e "$MOCK_GATEWAY_PATCH" ]; then
        echo '{"items":[{"kind":"WasmPlugin","metadata":{"name":"demo","namespace":"higress-system","resourceVersion":"5","annotations":{"addon.w7panel.com/plugin-support-rule":"true"}},"spec":{"matchRules":[{}]}}]}'
      else
        echo '{"items":[{"kind":"WasmPlugin","metadata":{"name":"demo","namespace":"higress-system","resourceVersion":"4","annotations":{"w7.cc/plugin-enabled":"true"}},"spec":{"matchRules":[{}]}}]}'
      fi
      exit 0
    fi
    if [ "$2" = microapps.w7panel.com ]; then
      [ "$3" = -A ]
      echo microapps >> "$MOCK_LOG"
      if [ -e "$MOCK_MICRO" ] && [ ! -e "$MOCK_DEPENDENCIES" ]; then
        [ "$MOCK_FAIL" != read-dependencies ] || exit 1
        if [ ! -e "$MOCK_DEPENDENCY_PATCH" ]; then
          echo '{"items":[{"metadata":{"name":"plugin","namespace":"tenant","resourceVersion":"4","labels":{"w7panel.com/group-name":"demo","w7panel.com/depends-old":"true"}}}]}'
          exit 0
        fi
      fi
      echo '{"items":[{"metadata":{"name":"menu","namespace":"tenant","resourceVersion":"3","labels":{"w7.cc/group-name":"menu","w7.cc/order":"2","w7panel.com/order":"5"},"annotations":{"w7.cc/manifest-type":"gateway-plugin"}}}]}'
      exit 0
    fi
    if [ "$2" = appgroups.w7panel.com ]; then
      [ "$3" = -A ]
      echo migrate-appgroup-metadata.sh >> "$MOCK_LOG"
      if [ -e "$MOCK_METADATA" ] && [ ! -e "$MOCK_CALLBACKS" ]; then
        [ "$MOCK_FAIL" != read-callbacks ] || exit 1
        if [ -e "$MOCK_CALLBACK_PATCH" ]; then
          echo '{"items":[{"metadata":{"name":"callback","namespace":"tenant","resourceVersion":"4","annotations":{"addon.w7panel.com/ticket":"fixture"}}}]}'
        else
          echo '{"items":[{"metadata":{"name":"callback","namespace":"tenant","resourceVersion":"3","labels":{"w7.cc/manifest-type":"docker"},"annotations":{"w7panel.com/ticket":"fixture"}}}]}'
        fi
        exit 0
      fi
      if [ -e "$MOCK_METADATA" ] && [ ! -e "$MOCK_FLAGS" ]; then
        [ "$MOCK_FAIL" != read-flags ] || exit 1
        if [ -e "$MOCK_FLAGS_PATCH" ]; then
          echo '{"items":[{"metadata":{"name":"flags","namespace":"tenant","resourceVersion":"4","labels":{"w7panel.com/deny-delete":"true"}}}]}'
        else
          echo '{"items":[{"metadata":{"name":"flags","namespace":"tenant","resourceVersion":"3","labels":{"addon.w7panel.com/deny-delete":"true","w7.cc/core-app":"true"}}}]}'
        fi
        exit 0
      fi
      if [ -e "$MOCK_PATCH" ]; then
        echo '{"items":[{"metadata":{"name":"demo","namespace":"tenant","resourceVersion":"2","labels":{"w7.cc/manifest-type":"docker","w7panel.com/addon-type":"docker"}},"spec":{"type":"zpk"}}]}'
      else
        echo '{"items":[{"metadata":{"name":"demo","namespace":"tenant","resourceVersion":"1","labels":{"w7.cc/manifest-type":"docker"}},"spec":{"type":"zpk"}}]}'
      fi
      exit 0
    fi
    [ "$2" = crd ] && [ "$3" = appgroups.w7panel.com ] || exit 1
    [ "$MOCK_FAIL" != get-crd ] || exit 1
    jq -n --arg gateway "$(test ! -f "$MOCK_GATEWAY" || echo true)" \
      --arg micro "$(test ! -f "$MOCK_MICRO" || echo true)" --arg old "$(test ! -f "$MOCK_MARKER" || echo true)" \
      --arg dependencies "$(test ! -f "$MOCK_DEPENDENCIES" || echo true)" \
      --arg workload "$(test ! -f "$MOCK_WORKLOAD_FLAGS" || echo true)" \
      --arg jobs "$(test ! -f "$MOCK_JOB_LABELS" || echo true)" \
      --arg shells "$(test ! -f "$MOCK_SHELLS" || echo true)" \
      --arg flags "$(test ! -f "$MOCK_FLAGS" || echo true)" \
      --arg callbacks "$(test ! -f "$MOCK_CALLBACKS" || echo true)" \
      --arg metadata "$(test ! -f "$MOCK_METADATA" || echo true)" \
      --arg annotations "$(test ! -f "$MOCK_ANNOTATIONS" || echo true)" \
      '{metadata:{annotations:{"w7panel.com/application-annotations-migration-complete":$annotations,"w7panel.com/microapp-metadata-migration-complete":$micro,"w7panel.com/legacy-crd-migration-complete":$old,
        "w7panel.com/job-labels-migration-complete":$jobs,"w7panel.com/remove-shells-migration-complete":$shells,
        "w7panel.com/dependency-labels-migration-complete":$dependencies,"w7panel.com/workload-flags-migration-complete":$workload,
        "w7panel.com/appgroup-flags-migration-complete":$flags,"w7panel.com/install-callbacks-migration-complete":$callbacks,"w7panel.com/appgroup-metadata-migration-complete":$metadata,"w7panel.com/gateway-metadata-migration-complete":$gateway}}}'
    ;;
  patch)
    if [ "$2" = jobs.batch ]; then
      [ "$3 $4 $5" = "manual -n tenant" ]
      while [ "$1" != --patch-file ]; do shift; done
      jq -e '. == {metadata:{resourceVersion:"12",labels:{"w7panel.com/job-source":"appgroup","w7panel.com/group-name":"tenant.shop"}}}' "$2" >/dev/null
      [ "$MOCK_FAIL" != patch-job-labels ] || exit 1
      touch "$MOCK_JOB_LABEL_PATCH"
      exit 0
    fi
    if [ "$2" = deployments.apps ]; then
      [ "$3 $4 $5" = "web -n tenant" ]
      while [ "$1" != --patch-file ]; do shift; done
      jq -e '.metadata == {resourceVersion:"8",annotations:{"w7panel.com/deny-delete":"true","addon.w7panel.com/deny-delete":null}}' "$2" >/dev/null
      [ "$MOCK_FAIL" != patch-workload-flags ] || exit 1
      touch "$MOCK_WORKLOAD_PATCH"
      exit 0
    fi
    if [ "$2" = microapps.w7panel.com ] && [ "$3" = plugin ]; then
      [ "$4 $5" = "-n tenant" ]
      while [ "$1" != --patch-file ]; do shift; done
      jq -e '.metadata == {resourceVersion:"4",labels:{"w7panel.com/depends-old":null}}' "$2" >/dev/null
      [ "$MOCK_FAIL" != patch-dependencies ] || exit 1
      touch "$MOCK_DEPENDENCY_PATCH"
      exit 0
    fi
    if [ "$2" = ingresses.networking.k8s.io ]; then
      [ "$3 $4 $5" = "site -n tenant" ]
      while [ "$1" != --patch-file ]; do shift; done
      jq -e '. == {metadata:{resourceVersion:"6",annotations:{"addon.w7panel.com/tls-route":"passthrough"}}}' "$2" >/dev/null
      [ ! -e "$MOCK_INGRESS_PATCH" ] && [ "$MOCK_FAIL" != patch-ingress ] || exit 1
      touch "$MOCK_INGRESS_PATCH"
      exit 0
    fi
    if [ "$2" = wasmplugins.extensions.higress.io ]; then
      [ "$3 $4 $5" = "demo -n higress-system" ]
      while [ "$1" != --patch-file ]; do shift; done
      jq -e '. == {metadata:{resourceVersion:"4",annotations:{"addon.w7panel.com/plugin-support-rule":"true","w7.cc/plugin-enabled":null}}}' "$2" >/dev/null
      [ "$MOCK_FAIL" != gateway ] || exit 1
      touch "$MOCK_GATEWAY_PATCH"
      exit 0
    fi
    if [ "$2" = microapps.w7panel.com ]; then
      [ "$3" = menu ] && [ "$5" = tenant ] || exit 1
      while [ "$1" != --patch-file ]; do shift; done
      jq -e '. == {metadata:{resourceVersion:"3",labels:{"w7panel.com/group-name":"menu"},annotations:{"addon.w7panel.com/manifest-type":"gateway-plugin"}}}' "$2" >/dev/null
      [ "$MOCK_FAIL" != microapps ] || exit 1
      exit 0
    fi
    if [ "$2" = appgroups.w7panel.com ] && [ "$3" = flags ]; then
      while [ "$1" != --patch-file ]; do shift; done
      jq -e '.metadata == {resourceVersion:"3",labels:{"w7panel.com/deny-delete":"true","addon.w7panel.com/deny-delete":null}}' "$2" >/dev/null
      [ "$MOCK_FAIL" != patch-flags ] || exit 1
      touch "$MOCK_FLAGS_PATCH"
      exit 0
    fi
    if [ "$2" = appgroups.w7panel.com ] && [ "$3" = callback ]; then
      while [ "$1" != --patch-file ]; do shift; done
      jq -e '.metadata == {resourceVersion:"3",annotations:{"addon.w7panel.com/ticket":"fixture","w7panel.com/ticket":null}}' "$2" >/dev/null
      [ "$MOCK_FAIL" != patch-callbacks ] || exit 1
      touch "$MOCK_CALLBACK_PATCH"
      exit 0
    fi
    [ ! -e "$MOCK_PATCH" ]
    [ "$2" = appgroups.w7panel.com ] && [ "$3" = demo ] && [ "$5" = tenant ] || exit 1
    while [ "$1" != --patch-file ]; do shift; done
    jq -e '.metadata == {resourceVersion:"1",labels:{"w7panel.com/addon-type":"docker"}}' "$2" >/dev/null
    [ "$MOCK_FAIL" != migrate-appgroup-metadata.sh ]
    touch "$MOCK_PATCH"
    ;;
  annotate)
    [ "$2" = crd ] && [ "$3" = appgroups.w7panel.com ] || exit 1
    case "$4" in
      w7panel.com/dependency-labels-migration-complete=true)
        [ -e "$MOCK_DEPENDENCY_PATCH" ] && [ "$MOCK_FAIL" != annotate-dependencies ] || exit 1
        touch "$MOCK_DEPENDENCIES" ;;
      w7panel.com/workload-flags-migration-complete=true)
        [ -e "$MOCK_WORKLOAD_PATCH" ] && [ "$MOCK_FAIL" != annotate-workload-flags ] || exit 1
        touch "$MOCK_WORKLOAD_FLAGS" ;;
      w7panel.com/job-labels-migration-complete=true)
        [ -e "$MOCK_JOB_LABEL_PATCH" ] && [ "$MOCK_FAIL" != annotate-job-labels ] || exit 1
        touch "$MOCK_JOB_LABELS" ;;
      w7panel.com/remove-shells-migration-complete=true)
        touch "$MOCK_SHELLS" ;;
      w7panel.com/application-annotations-migration-complete=true)
        [ -e "$MOCK_INGRESS_PATCH" ] && [ "$MOCK_FAIL" != annotate-annotations ] || exit 1
        [ "$5" = --overwrite ] || exit 1
        touch "$MOCK_ANNOTATIONS" ;;
      w7panel.com/gateway-metadata-migration-complete=true)
        [ -e "$MOCK_GATEWAY_PATCH" ] && [ "$MOCK_FAIL" != annotate-gateway ] || exit 1
        touch "$MOCK_GATEWAY" ;;
      w7panel.com/microapp-metadata-migration-complete=true) touch "$MOCK_MICRO" ;;
      w7panel.com/legacy-crd-migration-complete=true) touch "$MOCK_MARKER" ;;
      w7panel.com/appgroup-metadata-migration-complete=true)
        [ -e "$MOCK_PATCH" ] && [ "$MOCK_FAIL" != annotate-metadata ] || exit 1
        [ "$5" = w7panel.com/install-callbacks-migration-complete=true ] || exit 1
        [ "$6" = w7panel.com/appgroup-flags-migration-complete=true ] || exit 1
        touch "$MOCK_METADATA" "$MOCK_CALLBACKS" "$MOCK_FLAGS" ;;
      w7panel.com/appgroup-flags-migration-complete=true)
        [ -e "$MOCK_FLAGS_PATCH" ] && [ "$MOCK_FAIL" != annotate-flags ] || exit 1
        touch "$MOCK_FLAGS" ;;
      w7panel.com/install-callbacks-migration-complete=true)
        [ -e "$MOCK_CALLBACK_PATCH" ] && [ "$MOCK_FAIL" != annotate-callbacks ] || exit 1
        touch "$MOCK_CALLBACKS" ;;
      *) exit 1 ;;
    esac
    ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$test_dir/kubectl"
cp "$script_dir/migrate-appgroup-metadata.sh" "$test_dir/shell/"
for script in migrate-panel-crds migrate-crd-groups migrate-addon-crds; do
  cat > "$test_dir/shell/$script.sh" <<'EOF'
#!/bin/sh
set -eu
if [ "$(basename "$0")" = migrate-addon-crds.sh ]; then
  [ "$#" -eq 1 ] && [ "$1" = --apply ] || exit 1
fi
echo "$(basename "$0")" >> "$MOCK_LOG"
[ "$(basename "$0")" != "$MOCK_FAIL" ]
EOF
done

export KO_DATA_PATH="$test_dir" KUBECTL="$test_dir/kubectl"
export MOCK_DEPENDENCIES="$test_dir/dependencies" MOCK_DEPENDENCY_PATCH="$test_dir/dependency-patch"
export MOCK_WORKLOAD_FLAGS="$test_dir/workload-flags" MOCK_WORKLOAD_PATCH="$test_dir/workload-patch"
export MOCK_JOB_LABELS="$test_dir/job-labels" MOCK_JOB_LABEL_PATCH="$test_dir/job-label-patch"
export MOCK_SHELLS="$test_dir/remove-shells"
export MOCK_MICRO="$test_dir/micro"
export MOCK_ANNOTATIONS="$test_dir/annotations" MOCK_INGRESS_PATCH="$test_dir/ingress-patch"
export MOCK_GATEWAY_CRD="$test_dir/gateway-crd" MOCK_GATEWAY="$test_dir/gateway" MOCK_GATEWAY_PATCH="$test_dir/gateway-patch"
export MOCK_MARKER="$test_dir/complete" MOCK_LOG="$test_dir/events"
export MOCK_FLAGS="$test_dir/flags" MOCK_FLAGS_PATCH="$test_dir/flags-patch"
export MOCK_CALLBACKS="$test_dir/callbacks" MOCK_CALLBACK_PATCH="$test_dir/callback-patch"
export MOCK_METADATA="$test_dir/metadata" MOCK_PATCH="$test_dir/patched"
MOCK_FAIL=migrate-crd-groups.sh; export MOCK_FAIL
if sh "$script_dir/migrate-legacy-crds.sh"; then
  echo 'failed migration was accepted' >&2
  exit 1
fi
[ ! -e "$MOCK_MARKER" ]
[ ! -e "$MOCK_METADATA" ]

MOCK_FAIL=; export MOCK_FAIL
: > "$MOCK_LOG"
# Preview runs pending steps but may not patch resources or mark completion.
metadata_script="$test_dir/shell/migrate-appgroup-metadata.sh"
if sh "$metadata_script" --all -n tenant --apply > "$test_dir/log" 2>&1; then exit 1; fi
if sh "$metadata_script" --all --helm-releases > "$test_dir/log" 2>&1; then exit 1; fi
sh "$metadata_script" --all > "$test_dir/log"
grep -q 'PREVIEW ingresses.networking.k8s.io tenant/site' "$test_dir/log"
grep -q 'PREVIEW jobs.batch tenant/manual' "$test_dir/log"
[ ! -e "$MOCK_JOB_LABELS" ] && [ ! -e "$MOCK_JOB_LABEL_PATCH" ] || exit 1
if grep -q 'tenant/params' "$test_dir/log"; then exit 1; fi
[ ! -e "$MOCK_PATCH" ] && [ ! -e "$MOCK_INGRESS_PATCH" ] || exit 1
[ ! -e "$MOCK_METADATA" ] && [ ! -e "$MOCK_ANNOTATIONS" ] || exit 1
: > "$MOCK_LOG"
sh "$script_dir/migrate-legacy-crds.sh"
[ -e "$MOCK_MARKER" ]
[ -e "$MOCK_METADATA" ]
[ -e "$MOCK_ANNOTATIONS" ]
[ -e "$MOCK_JOB_LABELS" ]
[ -e "$MOCK_SHELLS" ]
sh "$metadata_script" --all > "$test_dir/log"
[ ! -s "$test_dir/log" ]
[ "$(cat "$MOCK_LOG")" = 'migrate-panel-crds.sh
migrate-crd-groups.sh
migrate-appgroup-metadata.sh
microapps
migrate-appgroup-metadata.sh
microapps
annotations
workload-flags
job-labels
migrate-appgroup-metadata.sh
microapps
migrate-addon-crds.sh' ]
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
[ "$(cat "$MOCK_LOG")" = 'migrate-panel-crds.sh
migrate-crd-groups.sh
migrate-appgroup-metadata.sh
microapps
migrate-appgroup-metadata.sh
microapps
annotations
workload-flags
job-labels
migrate-appgroup-metadata.sh
microapps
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

# Upgrading a cluster that already migrated its API groups must still run the
# AppGroup step. A failed read, patch or marker write is retryable.
rm "$MOCK_METADATA" "$MOCK_PATCH"
for MOCK_FAIL in get-crd migrate-appgroup-metadata.sh annotate-metadata; do
  : > "$MOCK_LOG"
  if sh "$script_dir/migrate-legacy-crds.sh" > "$test_dir/log" 2>&1; then
    echo "accepted failure: $MOCK_FAIL" >&2
    exit 1
  fi
  [ ! -e "$MOCK_METADATA" ]
  if grep -q migrate-addon-crds.sh "$MOCK_LOG"; then exit 1; fi
done
MOCK_FAIL=
: > "$MOCK_LOG"
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
[ -e "$MOCK_METADATA" ]
[ "$(cat "$MOCK_LOG")" = 'migrate-panel-crds.sh
migrate-crd-groups.sh
migrate-appgroup-metadata.sh
migrate-addon-crds.sh' ]

# An old metadata marker does not imply that callback annotations were moved.
rm "$MOCK_CALLBACKS"
for MOCK_FAIL in read-callbacks patch-callbacks annotate-callbacks; do
  : > "$MOCK_LOG"
  if sh "$script_dir/migrate-legacy-crds.sh" > "$test_dir/log" 2>&1; then exit 1; fi
  [ ! -e "$MOCK_CALLBACKS" ]
  if grep -q migrate-addon-crds.sh "$MOCK_LOG"; then exit 1; fi
done
MOCK_FAIL=
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
[ -e "$MOCK_CALLBACKS" ]
: > "$MOCK_LOG"
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
if grep -q migrate-appgroup-metadata.sh "$MOCK_LOG"; then exit 1; fi

# An old metadata marker does not imply that AppGroup labels were moved.
rm "$MOCK_FLAGS"
for MOCK_FAIL in read-flags patch-flags annotate-flags; do
  : > "$MOCK_LOG"
  if sh "$script_dir/migrate-legacy-crds.sh" > "$test_dir/log" 2>&1; then exit 1; fi
  [ ! -e "$MOCK_FLAGS" ]
  if grep -q migrate-addon-crds.sh "$MOCK_LOG"; then exit 1; fi
done
MOCK_FAIL=
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
[ -e "$MOCK_FLAGS" ]
: > "$MOCK_LOG"
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
if grep -q migrate-appgroup-metadata.sh "$MOCK_LOG"; then exit 1; fi

# These passes have independent markers even after all earlier metadata upgrades.
for step in dependencies workload-flags job-labels; do
  if [ "$step" = dependencies ]; then
    marker=$MOCK_DEPENDENCIES
    rm "$MOCK_DEPENDENCY_PATCH"
  elif [ "$step" = job-labels ]; then
    marker=$MOCK_JOB_LABELS
    rm "$MOCK_JOB_LABEL_PATCH"
  else
    marker=$MOCK_WORKLOAD_FLAGS
    rm "$MOCK_WORKLOAD_PATCH"
  fi
  rm "$marker"
  for MOCK_FAIL in read-"$step" patch-"$step" annotate-"$step"; do
    : > "$MOCK_LOG"
    if sh "$script_dir/migrate-legacy-crds.sh" > "$test_dir/log" 2>&1; then exit 1; fi
    [ ! -e "$marker" ]
    if grep -q migrate-addon-crds.sh "$MOCK_LOG"; then exit 1; fi
  done
  MOCK_FAIL=
  : > "$MOCK_LOG"
  sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
  [ -e "$marker" ]
  if [ "$step" = job-labels ]; then
    grep -qx job-labels "$MOCK_LOG"
    if grep -qx annotations "$MOCK_LOG"; then exit 1; fi
  fi
done

# An already migrated AppGroup must not prevent a MicroApp retry.
rm "$MOCK_MICRO"
MOCK_FAIL=microapps
if sh "$script_dir/migrate-legacy-crds.sh" > "$test_dir/log" 2>&1; then exit 1; fi
[ ! -e "$MOCK_MICRO" ]
MOCK_FAIL=
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
[ -e "$MOCK_MICRO" ]

# Even after earlier migrations, retry a failed read, patch or marker write.
rm "$MOCK_ANNOTATIONS" "$MOCK_INGRESS_PATCH"
for MOCK_FAIL in get-ingresses patch-ingress annotate-annotations; do
  : > "$MOCK_LOG"
  if sh "$script_dir/migrate-legacy-crds.sh" > "$test_dir/log" 2>&1; then exit 1; fi
  [ ! -e "$MOCK_ANNOTATIONS" ]
  if grep -q migrate-addon-crds.sh "$MOCK_LOG"; then exit 1; fi
done
MOCK_FAIL=
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
[ -e "$MOCK_ANNOTATIONS" ]

# Without Higress, do not mark the gateway step as complete. Even if earlier
# migrations finished, a later upgrade must migrate existing WasmPlugins.
[ ! -e "$MOCK_GATEWAY" ]
touch "$MOCK_GATEWAY_CRD"
for MOCK_FAIL in get-gateway-crd gateway annotate-gateway; do
  : > "$MOCK_LOG"
  if sh "$script_dir/migrate-legacy-crds.sh" > "$test_dir/log" 2>&1; then
    echo "accepted failure: $MOCK_FAIL" >&2
    exit 1
  fi
  [ ! -e "$MOCK_GATEWAY" ]
  if grep -q migrate-addon-crds.sh "$MOCK_LOG"; then exit 1; fi
done
MOCK_FAIL=
: > "$MOCK_LOG"
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
[ -e "$MOCK_GATEWAY" ]
[ "$(cat "$MOCK_LOG")" = 'migrate-panel-crds.sh
migrate-crd-groups.sh
gateway
migrate-addon-crds.sh' ]
MOCK_FAIL=get-gateway-crd
: > "$MOCK_LOG"
sh "$script_dir/migrate-legacy-crds.sh" >/dev/null
[ "$(cat "$MOCK_LOG")" = 'migrate-panel-crds.sh
migrate-crd-groups.sh
migrate-addon-crds.sh' ]
