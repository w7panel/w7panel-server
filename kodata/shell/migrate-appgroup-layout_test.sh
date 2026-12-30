#!/bin/sh
set -eu
export state="$(mktemp -d)"
trap 'rm -rf "$state"' EXIT
script="$(dirname "$0")/migrate-appgroup-layout.sh"
kubectl patch --local -f "$(dirname "$0")/../crds/w7panel.com_appgroups.yaml" --type=merge -p '{}' -o json > "$state/final"
export KO_DATA_PATH="$state"
mkdir "$state/crds" "$state/shell" "$state/yaml"
cp "$(dirname "$0")/../yaml/image-build-appgroup.yaml" "$state/yaml/"
kubectl patch --local -f "$state/yaml/image-build-appgroup.yaml" --type=merge -p '{}' -o json > "$state/build-template"
jq -e '.metadata.labels | .["w7panel.com/core-app"]=="true" and .["w7panel.com/deny-delete"]=="true"' "$state/build-template" >/dev/null
echo '{"items":[]}' > "$state/batches"
cp "$(dirname "$0")/../crds/w7panel.com_appgroups.yaml" "$state/crds/"
for name in group-scope legacy-crds; do
  echo "echo $name >> \"\$state/events\"" > "$state/shell/migrate-$name.sh"
done
jq -e '.spec.versions[0].schema.openAPIV3Schema.properties.spec |
  (.required | index("info")!=null) and
  (.properties | .install and .scheduling and .version==null and .resourceLimits==null and .addon.properties.version==null)' "$state/final" >/dev/null
export KUBECTL="$state/kubectl"
cat > "$KUBECTL" <<'MOCK'
#!/bin/sh
set -eu
case "$1" in
  get)
    if [ "$2" = pods ]; then
      [ "$6" = "app=panel,w7panel.com/group-transition=true" ]
      if [ -f "$state/transition-pod" ]; then echo pod/demo; fi
    elif [ "$2" = configmap ]; then
      printf '%s' "${PHASE:-}"
    elif [ "$2" = crd ] && [ "$3" = workloads.w7panel.com ]; then
      printf '%s' "${WORKLOAD_SCOPE:-Cluster}"
    elif [ "$2" = crd ]; then
      [ "${FAIL:-}" != "$3" ] || exit 1
      [ "$3" = appgroups.w7panel.com ]
      cat "$state/live"
    elif [ "$3" = -l ]; then
      [ "$2 $4" = "appgroups.w7panel.com w7panel.com/resource-type=batch" ]
      cat "$state/batches"
    elif [ "$3" = image-build ]; then
      [ "$2" = appgroups.w7panel.com ]
      if [ -f "$state/builder" ]; then echo image-build; fi
    else
      echo scan >> "$state/events"
      cat "$state/list"
    fi ;;
  create)
    [ "$3" = "$state/yaml/image-build-appgroup.yaml" ]
    [ ! -f "$state/builder" ]
    [ "${FAIL:-}" != create ] || exit 1
    echo create >> "$state/events"
    cp "$3" "$state/builder" ;;
  annotate)
    if [ "$4" = w7panel.com/domains-migration-complete=true ]; then
      [ "$2 $3 $5" = "crd appgroups.w7panel.com --overwrite" ]
      [ "$(tail -1 "$state/domain-runs")" = --apply ]
      jq '.metadata.annotations["w7panel.com/domains-migration-complete"]="true"' "$state/live" > "$state/next"
      mv "$state/next" "$state/live"
      exit 0
    fi
    if [ "$4" = w7panel.com/build-group-labels-migrated=true ]; then
      [ "$2 $3 $5" = "crd appgroups.w7panel.com --overwrite" ]
      jq '.metadata.annotations["w7panel.com/build-group-labels-migrated"]="true"' "$state/live" > "$state/next"
      mv "$state/next" "$state/live"
      exit 0
    fi
    if [ "$4" = w7panel.com/panel-tasks-migrated=true ]; then
      [ "$2 $3 $5" = "crd appgroups.w7panel.com --overwrite" ]
      [ "${FAIL:-}" != task-marker ] || exit 1
      jq '.metadata.annotations["w7panel.com/panel-tasks-migrated"]="true"' "$state/live" > "$state/next"
      mv "$state/next" "$state/live"
      exit 0
    fi
    [ "$4" = w7panel.com/image-build-initialized=true ]
    [ "${FAIL:-}" != annotate ] || exit 1
    echo initialized >> "$state/events"
    jq '.metadata.annotations["w7panel.com/image-build-initialized"]="true"' "$state/live" > "$state/next"
    mv "$state/next" "$state/live" ;;
  apply)
    case "$3" in
      */transition)
        echo transition >> "$state/events"
        cp "$3" "$state/transition"
        cp "$3" "$state/live"
        if [ "${FAIL:-}" = schema ]; then echo '{}'; else cat "$3"; fi ;;
      */w7panel.com_appgroups.yaml)
        echo final >> "$state/events"
        jq --slurpfile live "$state/live" '
          .metadata.annotations += ($live[0].metadata.annotations // {}) |
          .metadata.annotations["w7panel.com/legacy-crd-migration-complete"]="true"' "$state/final" > "$state/next"
        mv "$state/next" "$state/live" ;;
      *) exit 1 ;;
    esac ;;
  label)
    if [ "$2" = appgroups.w7panel.com ]; then
      [ "$4 $5 $6 $7" = "w7panel.com/core-app=true w7panel.com/deny-delete=true --resource-version=17 --overwrite" ]
      [ "${FAIL:-}" != build-label ] || exit 1
      echo "$3" >> "$state/labeled"
      exit 0
    fi
    [ "$2 $3 $4 $5 $6" = "pod demo -n default w7panel.com/group-transition=true" ]
    touch "$state/transition-pod"
    if [ -f "$state/finish-on-label" ]; then cp "$state/current" "$state/live"; fi ;;
  rollout)
    [ "$3" = deployment/panel ]
    echo "$2" >> "$state/events"
    if [ "$2" = status ]; then rm "$state/transition-pod"; fi ;;
  wait) exit 0 ;;
  patch)
    if [ "$2" = --local ] && [ "$4" = "$state/yaml/image-build-appgroup.yaml" ]; then cat "$state/build-template"; exit 0; fi
    if [ "$2" = --local ]; then cat "$state/final"; exit 0; fi
    [ "$2" = appgroups.w7panel.com ] && [ "$4" = --type=json ] && [ "$5" = --patch-file ]
    [ "${FAIL:-}" != "$3" ] || exit 1
    jq -e --slurpfile patch "$6" --arg name "$3" '
      $patch[0] as $p | (.items[] | select(.metadata.name==$name)) |=
      (if $p[0]!={op:"test",path:"/metadata/resourceVersion",value:.metadata.resourceVersion}
       then error("unguarded write") else . end |
       .spec=$p[1].value | if $p[2] then .status=$p[2].value else . end |
       .metadata.resourceVersion="2")' "$state/list" > "$state/next"
    mv "$state/next" "$state/list"
    echo "$3" >> "$state/writes"
    jq --arg name "$3" '.items[]|select(.metadata.name==$name)' "$state/list" ;;
  *) exit 1 ;;
esac
MOCK
cat > "$state/shell/migrate-panel-tasks.sh" <<'MOCK'
#!/bin/sh
set -eu
[ "$#" = 0 ]
if [ -n "${EXPECT_TRANSITION:-}" ]; then [ -f "$state/transition-pod" ]; fi
jq -e '.spec.versions[0].schema.openAPIV3Schema.properties.spec.required | index("info") != null' "$state/live" >/dev/null
echo run >> "$state/task-runs"
[ "${FAIL:-}" != tasks ]
MOCK
cat > "$state/shell/migrate-appgroup-domains.sh" <<'MOCK'
#!/bin/sh
set -eu
[ "$#" = 1 ] && [ "$1" = --apply ]
jq -e '.spec.versions[0].schema.openAPIV3Schema.properties.status.properties.network.properties.domains.items.type=="string"' "$state/live" >/dev/null
echo "$1" >> "$state/domain-runs"
[ "${FAIL:-}" != domains ]
MOCK
chmod +x "$KUBECTL"
cat > "$state/list" <<'JSON'
{"items":[
 {"metadata":{"name":"php","resourceVersion":"1"},"spec":{"identifie":"php","title":"Original","logo":"logo","description":"text","info":{"title":"Mine","description":""},"addon":{"title":"Original","version":"1","upgradingVersion":"2"},"type":"helm","isHelm":true,"version":"1","upgradingVersion":"2","zpkUrl":"url","helmConfig":{"chartName":"c","version":"4","repository":""},"resourceLimits":{},"dependencies":[{"name":"dep"}]},"status":{"deployStatus":"failed","deployInfo":[],"items":[],"ready":false,"isZeroReplicas":false}},
 {"metadata":{"name":"queue","resourceVersion":"1","labels":{"w7panel.com/resource-type":"batch"}},"spec":{"title":"Build","version":"","queueingStrategy":"StrictFIFO","resourceLimits":{"resources":{"pods":"3"},"coveredResources":["pods"]},"nodeLabels":{"pool":"cpu"},"tolerations":[{"operator":"Exists"}],"placementStrategy":"spread"},"status":{"scheduling":{"ready":true}}},
 {"metadata":{"name":"demo","resourceVersion":"1"},"spec":{"version":"1","upgradingVersion":"","title":"Demo","type":"helm"}},
 {"metadata":{"name":"done","resourceVersion":"9"},"spec":{"info":{},"install":{"version":"9"}},"status":{"version":"8","deployStatus":"deploying","deployInfo":[{"identifie":"db","title":"DB","deployStatus":"deploying","resourcesList":[{"name":"setup","apiVersion":"batch/v1","kind":"Job","namespace":"default","deployTitle":"Setup","deployStatus":"unknown"}]}],"items":[{"kind":"Deployment","namespace":"team","name":"db","deployStatus":"deployed"}],"ready":true,"isZeroReplicas":false,"scheduling":{"ready":false,"phase":"Pending"}}},
 {"metadata":{"name":"parent","resourceVersion":"1","annotations":{"w7panel.com/parent-root":"true"}},"spec":{"type":"helm","isHelm":true,"version":"1"}},
 {"metadata":{"name":"first","resourceVersion":"1"},"spec":{"version":"2","upgradingVersion":"2"},"status":{"deployStatus":"failed"}},
 {"metadata":{"name":"pending","resourceVersion":"1"},"spec":{"version":"2"},"status":{"deployStatus":"deploying"}},
 {"metadata":{"name":"success","resourceVersion":"1"},"spec":{"version":"2","upgradingVersion":"2"},"status":{"deployStatus":"deployed"}},
 {"metadata":{"name":"restored","resourceVersion":"1"},"spec":{"info":{}}}
]}
JSON
# API rename already completed but the stored records still need conversion.
echo '{"metadata":{"annotations":{"w7panel.com/legacy-crd-migration-complete":"true"}},"spec":{"scope":"Cluster"}}' > "$state/live"
for fault in appgroups.w7panel.com schema; do
  if FAIL="$fault" sh "$script"; then exit 1; fi
  [ ! -f "$state/writes" ]
done
if FAIL=queue sh "$script"; then exit 1; fi
[ ! -f "$state/task-runs" ]
if grep -q final "$state/events"; then exit 1; fi
jq -e '.spec.versions[0].schema.openAPIV3Schema.properties.spec |
  .required==null and (.properties | .info and .install and .scheduling and .version and .resourceLimits and .addon.properties.version)' "$state/transition" >/dev/null
jq -e '.metadata.annotations["w7panel.com/image-build-initialized"]=="pending"' "$state/transition" >/dev/null
: > "$state/events"
sh "$script"
[ "$(cat "$state/events")" = "$(printf 'group-scope\ntransition\nlegacy-crds\nscan\nscan\ncreate\ninitialized\nfinal')" ]
[ "$(cat "$state/writes")" = "$(printf 'php\nqueue\ndemo\ndone\nparent\nfirst\npending\nsuccess')" ]
: > "$state/events"
sh "$script"
[ "$(cat "$state/events")" = "$(printf 'group-scope\nlegacy-crds\nfinal')" ]
[ "$(cat "$state/task-runs")" = run ]
# Upgrade queues in both scopes even when the old task migration already ran.
jq 'del(.metadata.annotations["w7panel.com/build-group-labels-migrated"])' "$state/live" > "$state/next"
mv "$state/next" "$state/live"
jq '.metadata.resourceVersion="17" | . as $protected |
  del(.metadata.labels["w7panel.com/deny-delete"], .metadata.labels["w7panel.com/core-app"]) |
  {items:[., (.metadata.name="team.image-build" | .metadata.labels["w7panel.com/namespace"]="team"),
    (.metadata.name="other.image-build"), (.metadata.deletionTimestamp="now"), (.spec.identifie="other"),
    (.spec.scheduling=null), $protected]}' "$state/build-template" > "$state/batches"
if FAIL=build-label sh "$script"; then exit 1; fi
jq -e '.metadata.annotations["w7panel.com/build-group-labels-migrated"]==null' "$state/live" >/dev/null
sh "$script"
sh "$script"
[ "$(cat "$state/labeled")" = "$(printf 'image-build\nteam.image-build')" ]
echo '{"items":[]}' > "$state/batches"
# Earlier releases may already have the final layout but lack the task marker.
jq 'del(.metadata.annotations["w7panel.com/panel-tasks-migrated"])' "$state/live" > "$state/next"
mv "$state/next" "$state/live"
: > "$state/task-runs"
for fault in tasks task-marker; do
  if FAIL="$fault" sh "$script"; then exit 1; fi
  jq -e '.metadata.annotations["w7panel.com/panel-tasks-migrated"]==null' "$state/live" >/dev/null
done
sh "$script"
jq -e '.metadata.annotations["w7panel.com/panel-tasks-migrated"]=="true"' "$state/live" >/dev/null
sh "$script"
[ "$(cat "$state/task-runs")" = "$(printf 'run\nrun\nrun')" ]
jq -e '
  .items[0] as $a | .items[1] as $b | .items[2] as $c |
  $a.spec.info=={name:"php",title:"Mine",description:"",icon:"logo"} and
  $a.spec.addon=={title:"Original"} and $a.spec.install.version=="2" and
  $a.spec.install.helmConfig.version=="4" and $a.spec.install.isHelm and $a.spec.install.zpkUrl=="url" and
  $a.status.install.version=="1" and $a.status.install.phase=="failed" and
  ($a.spec|keys)==["addon","dependencies","identifie","info","install"] and
  $b.spec.scheduling.resourceLimits.resources.pods=="3" and $b.spec.scheduling.queueingStrategy=="StrictFIFO" and
  $b.spec.scheduling.nodeLabels.pool=="cpu" and $b.spec.scheduling.placementStrategy=="spread" and
  $b.spec.scheduling.tolerations[0].operator=="Exists" and $b.status.scheduling.ready and $b.spec.install==null and
  $c.spec.install.version=="1" and $c.status.install.version=="1" and .items[3].status.install.version=="8" and
  .items[3].spec=={info:{},install:{version:"9"}} and
  (.items[3].status | (keys==["install","runtime","scheduling"]) and
    .install.phase=="deploying" and (.install | has("items") or has("job") | not) and
    .runtime=={ready:true,isZeroReplicas:false,items:[{kind:"Deployment",namespace:"team",name:"db",deployStatus:"deployed"}]} and
    .scheduling=={ready:false,phase:"Pending"}) and
  .items[4].spec.install=={type:"custom"} and .items[4].status.install.version==null and
  .items[5].spec.install.version=="2" and .items[5].status.install.version==null and
  .items[6].spec.install.version=="2" and .items[6].status.install.version==null and
  .items[7].status.install.version=="2" and (.items[8] | has("status") | not)
' "$state/list" >/dev/null
cp "$state/transition" "$state/live"
jq '.items[0].spec.version="2"' "$state/list" > "$state/next"
mv "$state/next" "$state/list"
if sh "$script" 2>"$state/error"; then exit 1; fi
grep -q 'conflicting value for status.install.version' "$state/error"
jq '.items[0].spec.version="different"' "$state/list" > "$state/next"
mv "$state/next" "$state/list"
if sh "$script" 2>/dev/null; then exit 1; fi
# A cluster with the previous grouped spec still needs status migration.
jq '.metadata.annotations["w7panel.com/legacy-crd-migration-complete"]="true" |
    .spec.versions[0].schema.openAPIV3Schema.properties.status.properties |=
    (del(.runtime,.install) + {version:{type:"string"},deployInfo:{type:"array"}})' "$state/final" > "$state/live"
echo '{"items":[{"metadata":{"name":"mixed","resourceVersion":"1"},"spec":{"info":{}},"status":{"ready":false,"runtime":{"ready":true}}}]}' > "$state/list"
if sh "$script" 2>"$state/error"; then exit 1; fi
grep -q 'conflicting value for ready' "$state/error"
jq -e '.spec.versions[0].schema.openAPIV3Schema.properties.status |
  .required==null and (.properties | .install and .runtime and .items and .deployInfo.items["x-kubernetes-preserve-unknown-fields"])' "$state/transition" >/dev/null
# A fresh installation retries failed initialization, preserving an existing group.
: > "$state/live"
echo '{"items":[]}' > "$state/list"
rm "$state/builder"
if FAIL=create sh "$script"; then exit 1; fi
if FAIL=annotate sh "$script"; then exit 1; fi
grep -q '^  name: image-build$' "$state/builder"
grep -q 'kind: AppGroup' "$state/builder"
grep -q 'queueingStrategy: StrictFIFO' "$state/builder"
echo existing > "$state/builder"
sh "$script"
[ "$(cat "$state/builder")" = existing ]
# A disabled queue stays disabled on repeated upgrades.
rm "$state/builder"
sh "$script"
[ ! -f "$state/builder" ]
cp "$state/final" "$state/live"
sh "$script"
[ ! -f "$state/builder" ]
for entry in upgrade.sh k3k-agent-upgrade.sh; do
  grep -Fq 'sh "$KO_DATA_PATH/shell/migrate-appgroup-layout.sh" || exit 1' "$(dirname "$0")/$entry"
done

# Use the real deployment entrypoint with a stub executable and local API.
cat > "$state/w7panel" <<'MOCK'
#!/bin/sh
printf '%s %s %s %s\n' "$1" "$APP_WATCH" "$K8S_WATCH" "$WEBHOOK_ENABLED"
MOCK
chmod +x "$state/w7panel"
export PATH="$state:$PATH" APP_WATCH=true K8S_WATCH=true WEBHOOK_ENABLED=true
export METADATA_NAME=demo HELM_NAMESPACE=default GROUP_MIGRATION_POD=upgrade DEPLOYMENT_NAME=panel
export GROUP_MIGRATION_NAMESPACE=default
start="$(dirname "$0")/start-panel.sh"
cp "$state/live" "$state/current"
[ "$(sh "$start" server:start)" = "server:start true true true" ]
sh "$start" --ready
[ ! -f "$state/transition-pod" ]
# Upgrading from a current layout without status.network must wait for the new schema
# without rescanning unrelated fields or dropping the old default annotation.
jq 'del(.spec.versions[].schema.openAPIV3Schema.properties.status.properties.network,
        .metadata.annotations["w7panel.com/domains-migration-complete"])' "$state/current" > "$state/live"
[ "$(sh "$start" server:start)" = "server:group-transition false false true" ]
if sh "$start" --ready; then exit 1; fi
: > "$state/events"
: > "$state/domain-runs"
if FAIL=domains sh "$script"; then exit 1; fi
jq -e '.metadata.annotations["w7panel.com/domains-migration-complete"]==null' "$state/live" >/dev/null
[ "$(sh "$start" server:start)" = "server:group-transition false false true" ]
sh "$script"
sh "$script"
[ "$(grep -c -- --apply "$state/domain-runs")" = 2 ]
jq -e '.metadata.annotations["w7panel.com/domains-migration-complete"]=="true"' "$state/live" >/dev/null
if grep -Eq '^(scan|transition)$' "$state/events"; then exit 1; fi
[ "$(sh "$start" server:start)" = "server:start true true true" ]
sh "$start" --ready
[ ! -f "$state/transition-pod" ]
if FAIL=appgroups.w7panel.com sh "$start" server:start; then exit 1; fi
[ "$(WORKLOAD_SCOPE=Namespaced sh "$start" server:start)" = "server:group-transition false false true" ]
[ "$(PHASE=restore sh "$start" server:start)" = "server:group-transition false false true" ]
[ "$(PHASE=tasks sh "$start" server:start)" = "server:group-transition false false true" ]
[ "$(PHASE=rollback K8S_WATCH=false sh "$start" server:start)" = "server:group-transition false false false" ]
cp "$state/transition" "$state/live"
[ "$(sh "$start" server:start)" = "server:group-transition false false true" ]
[ -f "$state/transition-pod" ]
: > "$state/events"
if FAIL=schema sh "$script"; then exit 1; fi
if grep -q restart "$state/events"; then exit 1; fi
[ -f "$state/transition-pod" ]
EXPECT_TRANSITION=true sh "$script"
[ "$(tail -3 "$state/events")" = "$(printf 'final\nrestart\nstatus')" ]
[ "$(sh "$start" server:start)" = "server:start true true true" ]
: > "$state/events"
sh "$script"
if grep -q restart "$state/events"; then exit 1; fi
# If publication races with Pod startup, recheck before serving transitional traffic.
touch "$state/finish-on-label"
cp "$state/transition" "$state/live"
[ "$(sh "$start" server:start)" = "server:start true true true" ]
# A retry picks up leftover transitional Pods even if the final schema was already published.
sh "$script"
[ "$(tail -3 "$state/events")" = "$(printf 'final\nrestart\nstatus')" ]

# A task error must release the transition service without recording success.
cp "$state/final" "$state/live"
touch "$state/transition-pod"
if PHASE=tasks FAIL=tasks sh "$script"; then exit 1; fi
[ -f "$state/transition-pod" ]
if FAIL=tasks sh "$script"; then exit 1; fi
[ ! -f "$state/transition-pod" ]
jq -e '.metadata.annotations["w7panel.com/panel-tasks-migrated"]==null' "$state/live" >/dev/null
sh "$script"
jq -e '.metadata.annotations["w7panel.com/panel-tasks-migrated"]=="true"' "$state/live" >/dev/null
