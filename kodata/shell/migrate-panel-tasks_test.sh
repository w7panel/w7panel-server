#!/bin/sh
# Exercise the real migration with a local kubectl stub.
set -eu
export state="$(mktemp -d)"
trap 'rm -rf "$state"' EXIT
script="$(dirname "$0")/migrate-panel-tasks.sh"
export KUBECTL="$state/kubectl" GROUP_MIGRATION_POD=upgrade GROUP_MIGRATION_NAMESPACE=default DEPLOYMENT_NAME=panel
cat > "$KUBECTL" <<'MOCK'
#!/bin/sh
set -eu
case "$1 $2" in
  "get configmap")
    [ "$3" = w7panel-group-scope-v1 ]
    if [ -f "$state/cm" ]; then cat "$state/cm"; fi ;;
  "create -n"|"replace -n")
    [ "$3" = kube-system ]
    if [ "${FAIL:-}" = release ] && jq -e '.data.phase=="complete"' "$5" >/dev/null; then exit 1; fi
    jq -e '.metadata.resourceVersion="1"' "$5" > "$state/cm"
    cat "$state/cm" ;;
  "get pod")
    [ "$3" = upgrade ]
    echo '{"metadata":{"uid":"upgrade-uid","namespace":"default"},"spec":{"serviceAccountName":"panel"}}' ;;
  "get pods")
    if [ -f "$state/transition" ]; then
      echo '{"items":[{"metadata":{"labels":{"w7panel.com/group-transition":"true"}},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}'
    else
      echo '{"items":[{"metadata":{}}]}'
    fi ;;
  "rollout restart")
    jq -e '.data.phase=="tasks" and .data.owner=="upgrade-uid"' "$state/cm" >/dev/null
    touch "$state/transition" ;;
  "rollout status") [ -f "$state/transition" ] ;;
  "get jobs.batch"|"get cronjobs.batch")
    [ "$3" = -A ]
    if [ "$2" = jobs.batch ]; then [ "$4 $5" = "-l type=job" ]; fi
    cat "$state/$2" ;;
  "get appgroups.w7panel.com")
    [ "$4" = --ignore-not-found ]
    if [ -f "$state/$3" ]; then cat "$state/$3"; fi ;;
  "create -f")
    name=$(jq -er .metadata.name "$3")
    [ ! -f "$state/$name" ]
    cp "$3" "$state/$name"
    echo "create $name" >> "$state/log"
    cat "$3" ;;
  "patch jobs.batch"|"patch cronjobs.batch")
    [ "$4 $6 $7" = "-n --type=merge --patch-file" ]
    jq -e '.data.phase=="tasks" and .data.owner=="upgrade-uid" and .data.user=="system:serviceaccount:default:panel"' "$state/cm" >/dev/null
    [ "${FAIL:-}" != "$3" ] || exit 1
    jq -e --arg ns "$5" --arg name "$3" --slurpfile patch "$8" '
      .items[] |= (if .metadata.name==$name and .metadata.namespace==$ns then
        {"w7panel.com/group-name":"default-jobs"} as $a |
        ({metadata:{annotations:$a,resourceVersion:.metadata.resourceVersion}} +
          (if .kind=="CronJob" then {spec:{jobTemplate:{metadata:{annotations:$a}}}} else {} end)) as $expected |
        if $patch[0]!=$expected then error("unexpected patch") else . * $patch[0] end
      else . end)' "$state/$2" > "$state/next"
    mv "$state/next" "$state/$2"
    echo "patch $5/$3" >> "$state/log"
    jq --arg ns "$5" --arg name "$3" '.items[] | select(.metadata.namespace==$ns and .metadata.name==$name)' "$state/$2" ;;
  *) exit 1 ;;
esac
MOCK
chmod +x "$KUBECTL"
echo '{"items":[]}' > "$state/jobs.batch"
echo '{"items":[]}' > "$state/cronjobs.batch"
sh "$script"
[ ! -e "$state/log" ]
[ ! -e "$state/cm" ]
jq -n '
  {kind:"Job",metadata:{name:"once",uid:"j",resourceVersion:"42",namespace:"team",
    labels:{type:"job",searchJob:"id"},annotations:{title:"once","w7.cc/job-source":"custom","w7.cc/job-source-name":"once"}},
    spec:{suspend:true,parallelism:3}} as $job |
  {items:[$job, ($job|.metadata.namespace="default"|.metadata.uid="other"),
    ($job|.metadata.name="external"|del(.metadata.annotations["w7.cc/job-source"])),
    ($job|.metadata.name="owned"|.metadata.ownerReferences=[{kind:"CronJob"}]),
    ($job|.metadata.name="install"|.metadata.labels["w7panel.com/helm-install"]="true"),
    ($job|.metadata.name="build"|.metadata.annotations["w7panel.com/group-name"]="image-build"),
    ($job|.metadata.name="helm"|.metadata.annotations["meta.helm.sh/release-name"]="app"),
    ($job|.metadata.name="template"|.spec.template.metadata.labels["w7.cc/group-name"]="app")
  ]}' > "$state/jobs.batch"
jq -n '
  {kind:"CronJob",metadata:{name:"daily",uid:"c",resourceVersion:"77",namespace:"team",annotations:{title:"daily"}},
    spec:{schedule:"0 0 * * *",suspend:true,jobTemplate:{metadata:{labels:{searchJob:"daily-id"},
      annotations:{"w7panel.com/job-source":"cronjob","w7panel.com/job-source-name":"daily"}}}}} as $cron |
  {items:[$cron, ($cron|.metadata.namespace="other"|.spec.jobTemplate.metadata.annotations["w7panel.com/group-name"]="app")]}
' > "$state/cronjobs.batch"
echo '{"metadata":{"name":"team.default-jobs","labels":{"w7panel.com/namespace":"team","w7panel.com/resource-type":"batch"}}}' > "$state/team.default-jobs"
if sh "$script" 2>/dev/null; then exit 1; fi
[ ! -e "$state/log" ]
rm "$state/team.default-jobs"
if FAIL=once sh "$script"; then exit 1; fi
jq -e '.data.phase=="complete" and .data.owner==null' "$state/cm" >/dev/null
[ "$(cat "$state/log")" = "$(printf 'create team.default-jobs\npatch team/daily')" ]
# A partially migrated group with quotas can no longer accept legacy tasks, even with waiting disabled.
cp "$state/team.default-jobs" "$state/unlimited"
jq '.spec.scheduling.resourceLimits={coveredResources:["pods"],resources:{pods:"1"}}' "$state/unlimited" > "$state/team.default-jobs"
if sh "$script" 2>/dev/null; then exit 1; fi
[ "$(cat "$state/log")" = "$(printf 'create team.default-jobs\npatch team/daily')" ]
mv "$state/unlimited" "$state/team.default-jobs"
sh "$script"
sh "$script"
[ "$(cat "$state/log")" = "$(printf 'create team.default-jobs\npatch team/daily\npatch team/once\ncreate default-jobs\npatch default/once')" ]
jq -e '.items[0] | .metadata.uid=="j" and .spec.suspend and .spec.parallelism==3' "$state/jobs.batch" >/dev/null
jq -e '.items[0] | .metadata.uid=="c" and .spec.suspend and .spec.jobTemplate.metadata.labels.searchJob=="daily-id"' "$state/cronjobs.batch" >/dev/null
jq -e '.spec.scheduling.queueingStrategy=="Disabled" and .metadata.labels["w7panel.com/namespace"]=="team"' "$state/team.default-jobs" >/dev/null
rm "$state/team.default-jobs"
sh "$script"
[ ! -e "$state/team.default-jobs" ]

# A killed upgrade can leave a checkpoint after its last patch.
jq '.data={phase:"tasks",owner:"upgrade-uid"}' "$state/cm" > "$state/checkpoint"
mv "$state/checkpoint" "$state/cm"
if FAIL=release sh "$script"; then exit 1; fi
jq -e '.data.phase=="tasks"' "$state/cm" >/dev/null
sh "$script"
jq -e '.data.phase=="complete" and .data.owner==null' "$state/cm" >/dev/null
