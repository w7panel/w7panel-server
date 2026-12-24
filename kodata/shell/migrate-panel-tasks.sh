#!/bin/sh
# Only the old panel drawer's unbound, standalone tasks are eligible.
set +x
set -eu
umask 077
[ "$#" -eq 0 ] || { echo "Panel task migration takes no arguments" >&2; exit 2; }
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
k() { "${KUBECTL:-kubectl}" "$@"; }

# CronJob identification lives on its Job template. Do not filter CronJobs
# by a top-level searchJob label or include their historical child Jobs.
k get cronjobs.batch -A -o json > "$tmp/crons"
k get jobs.batch -A -l type=job -o json > "$tmp/jobs"
jq -r '
  def present: . != null and . != "";
  def unbound:
    (.labels // {}) as $l | (.annotations // {}) as $a |
    .deletionTimestamp == null and ((.ownerReferences // []) | length == 0) and
    $a["w7panel.com/skip-appgroup-scheduling"] != "true" and
    (["w7panel.com/group-name","w7.cc/group-name","w7panel.com/jobgroup","group",
      "w7panel.com/release-name","w7.cc/release-name","meta.helm.sh/release-name","helm.sh/hook",
      "app.kubernetes.io/instance","app.kubernetes.io/managed-by","w7panel.com/suffix",
      "w7panel.com/helm-install","w7.cc/helm-install","w7panel.com/appgroup-namespace",
      "addon.w7panel.com/custom-hook","w7.cc/custom-hook","w7panel.com/shell-type","w7.cc/shell-type",
      "w7panel.com/cronjob-uid"] | all(. as $k | ([$l[$k],$a[$k]] | any(present) | not)));
  if (.items|type)!="array" then error("invalid task list") else .items[] end |
  def sourceKeys:
    . as $m | reduce ("job-source","job-source-name") as $name (.;
      reduce ("labels","annotations") as $type (.;
        .[$type]["w7panel.com/"+$name] //= $m[$type]["w7.cc/"+$name]));
  (.metadata | sourceKeys) as $m | "w7panel.com/job-source" as $source |
  select(($m | unbound) and ($m.annotations.title | present) and ($m.labels[$source] | present | not)) |
  select(if .kind=="Job" then
    $m.labels.type=="job" and ($m.labels.searchJob | present) and
    $m.annotations[$source]=="custom" and ($m.annotations[$source+"-name"] | present) and
    (.spec.template.metadata | unbound)
  elif .kind=="CronJob" then
    (.spec.jobTemplate.metadata | sourceKeys) as $j |
    ($m.annotations[$source] | present | not) and ($j.labels.searchJob | present) and
    $j.annotations[$source]=="cronjob" and $j.annotations[$source+"-name"]==$m.name and
    ($j.labels[$source] // "cronjob")=="cronjob" and ($j | unbound) and
    (.spec.jobTemplate.spec.template.metadata | unbound)
  else false end) |
  [$m.namespace, (if .kind=="Job" then "jobs.batch" else "cronjobs.batch" end), $m.name, $m.resourceVersion, $m.uid] |
  if all(present) then @tsv else error("missing task identity") end
' "$tmp/crons" "$tmp/jobs" > "$tmp/plan"

# Only an upgrade with pending writes needs the temporary admission server.
# The normal panel never accepts changes to an existing batch binding.
fail() { echo "panel tasks: $*" >&2; exit 1; }
. "$(dirname "$0")/group-migration-lock.sh"
read_state
if [ ! -s "$tmp/plan" ] && [ "$phase" != tasks ]; then exit 0; fi
case "$phase" in
  prepare|complete|tasks) ;;
  *) fail "group migration in progress" ;;
esac
phase=tasks
acquire_lock
finish_tasks() {
  result=$?
  trap - EXIT
  release_lock complete || result=1
  rm -rf "$tmp"
  exit "$result"
}
trap finish_tasks EXIT
[ -s "$tmp/plan" ] || exit 0
if [ -n "${DEPLOYMENT_NAME:-}" ]; then
  k get pods -n "$ns" -l "app=$DEPLOYMENT_NAME" -o json > "$tmp/panels"
  if jq -e 'any(.items[]; .metadata.deletionTimestamp==null and .metadata.labels["w7panel.com/group-transition"]!="true")' "$tmp/panels" >/dev/null; then
    k rollout restart "deployment/$DEPLOYMENT_NAME" -n "$ns"
  fi
fi
wait_controllers

while read -r ns resource name version uid; do
  if [ ! -f "$tmp/ready-$ns" ]; then
    group="$ns.default-jobs"
    if [ "$ns" = default ]; then group=default-jobs; fi
    k get appgroups.w7panel.com "$group" --ignore-not-found -o json > "$tmp/group"
    if [ ! -s "$tmp/group" ]; then
      jq -n --arg ns "$ns" --arg group "$group" '{
        apiVersion:"w7panel.com/v1alpha1",kind:"AppGroup",
        metadata:{name:$group,labels:{"w7panel.com/namespace":$ns,"w7panel.com/resource-type":"batch"},
          annotations:{"w7panel.com/migrated-from":"panel-tasks"},finalizers:["w7panel.com/finalizer"]},
        spec:{source:"local",identifie:"default-jobs",info:{name:"default-jobs",title:"默认任务"},
          scheduling:{queueingStrategy:"Disabled",placementStrategy:"spread"}}
      }' > "$tmp/new"
      k create -f "$tmp/new" -o json > "$tmp/group"
    fi
    # Only reuse a group created by a previous attempt at this migration.
    jq -e --arg ns "$ns" --arg group "$group" '
      .metadata.name==$group and .metadata.labels["w7panel.com/namespace"]==$ns and
      .metadata.labels["w7panel.com/resource-type"]=="batch" and .metadata.deletionTimestamp==null and
      .metadata.annotations["w7panel.com/migrated-from"]=="panel-tasks" and
      .spec.install==null and .spec.addon==null and .metadata.labels["w7panel.com/parent"]==null and
      (.spec.scheduling.resourceLimits.coveredResources | length)==0
    ' "$tmp/group" >/dev/null || { echo "Cannot migrate tasks to AppGroup $group: check ownership and scheduling" >&2; exit 1; }
    touch "$tmp/ready-$ns"
  fi
  jq -n --arg rv "$version" --arg resource "$resource" '
    {"w7panel.com/group-name":"default-jobs"} as $a |
    {metadata:{resourceVersion:$rv,annotations:$a}} |
    if $resource=="cronjobs.batch" then .spec.jobTemplate.metadata.annotations=$a else . end
  ' > "$tmp/patch"
  echo "Migrating $resource $ns/$name"
  k patch "$resource" "$name" -n "$ns" --type=merge --patch-file "$tmp/patch" -o json > "$tmp/result"
  jq -e --arg uid "$uid" --arg resource "$resource" '
    .metadata.uid==$uid and .metadata.annotations["w7panel.com/group-name"]=="default-jobs" and
    ($resource!="cronjobs.batch" or .spec.jobTemplate.metadata.annotations["w7panel.com/group-name"]=="default-jobs")
  ' "$tmp/result" >/dev/null || { echo "Task migration verification failed: $ns/$name" >&2; exit 1; }
done < "$tmp/plan"
