#!/bin/sh
# TODO: 下个大版本删除此脚本，并移除 migrate-legacy-crds.sh 中的自动调用和迁移标记逻辑。
# Run on the operator's workstation or in a panel maintenance container.
set -eu
umask 077
usage() {
    echo "Usage: $0 [--context NAME] [-n NAMESPACE] [--microapps | --gateway | --annotations | --helm-releases] [--apply] (default: preview all namespaces)"
}
mode=groups
apply=false
namespace=
context=
while [ "$#" -gt 0 ]; do
    case "$1" in
        --microapps|--gateway|--annotations|--helm-releases) [ "$mode" = groups ] || { usage >&2; exit 2; }; mode=$1 ;;
        --apply) apply=true ;;
        -n|--namespace) shift; namespace=${1:?namespace required} ;;
        --context) shift; context=${1:?context required} ;;
        -h|--help) usage; exit 0 ;;
        *) usage >&2; exit 2 ;;
    esac
    shift
done
kube() {
    if [ -n "$context" ]; then set -- --context "$context" "$@"; fi
    "${KUBECTL:-kubectl}" "$@"
}
command -v jq >/dev/null
tmp=$(mktemp -d "${TMPDIR:-/tmp}/appgroup-metadata.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
resource=appgroups.w7panel.com
workload_keys='["nginx-gateway","nginx_vhost_template","image_language","image_version","image_template","system_image_category"]'
if [ -n "$namespace" ]; then set -- -n "$namespace"; else set -- -A; fi
if [ "$mode" = groups ]; then
kube get "$resource" "$@" -o json > "$tmp/groups"

# Produce a minimal merge patch per resource. Never pass annotation values
# (including tickets) through command arguments or diagnostics.
jq -c --argjson workloadKeys "$workload_keys" '
def old: "w7.cc/";
def new: "w7panel.com/";
def addon: "addon.w7panel.com/";
def one:
    map(select(. != null and . != "")) | unique |
    if length > 1 then error("conflict") else .[0] end;
def delta($before; $after):
    # Legacy AppGroup keys are read-only, including unknown application keys.
    reduce (($before + $after) | keys[] | select(startswith(old) | not)) as $k
        ({}; if $before[$k] != $after[$k] then .[$k] = $after[$k] else . end);
def migrateRuntime($spec; $artifact):
    # Synthetic parents must not inherit installation credentials under new keys.
    (if (.a[new+"parent-root"] // .a[old+"parent-root"]) == "true" then []
     else ["ticket","panel-install-url","notify-installed"] end) as $install |
    reduce ($install[],"domains","default-domain","ingress-config","ingress-domains",
            "shells","bootstrap-owner","parent-root","helm-sync") as $k
        (.; ([.a[new+$k],.a[old+$k]] | one) as $v |
            if $v == null or (($k=="shells" or $k=="ingress-config") and ($v=="[]" or $v=="null"))
            then . else .a[new+$k]=$v end) |
    reduce ("parent","identifie") as $k
        (.; ([.l[new+$k],.l[old+$k],.a[old+$k],
              (if $k=="identifie" and $artifact then $spec.identifie else null end)] | one) as $v |
            if $v != null then .l[new+$k]=$v else . end);
def migrateArtifact:
    reduce $workloadKeys[] as $k (.;
        if .a[new+$k]==null and .a[old+$k]!=null then .a[new+$k]=.a[old+$k] else . end);
def migrateDependencies($spec):
    .l |= with_entries(select(.key | startswith(new+"depends-") | not)) |
    reduce ($spec.dependencies // [])[] as $dep (.; .l[new+"depends-"+$dep.name]="true");
def migrate:
    .metadata as $m | .spec as $spec |
    ($m.annotations // {}) as $a | ($m.labels // {}) as $l |
    select($m.deletionTimestamp == null) |
    (($spec.install.type // $spec.type) == "zpk" or ($spec.install.zpkUrl // $spec.zpkUrl // "") != "" or
     ($a[old+"zpk-url"] // "") != "" or $l["app.kubernetes.io/created-by"] == "zpk") as $artifact |
    {a:$a,l:$l} | migrateRuntime($spec; $artifact) |
    if (.l[new+"addon-type"] // "")=="" then
        ([$spec.addon.type, .l[old+"manifest-type"], .a[old+"manifest-type"]] | one) as $type |
        if $type != null then .l[new+"addon-type"]=$type else . end
    else . end |
    # Helm-restored groups may carry the same switches without a ZPK marker.
    (if .l[new+"resource-type"]=="batch" then new else addon end) as $prefix |
    reduce ("core-app","deny-delete","official-app") as $k
        (.; if .l[$prefix+$k]!=null then . else
            ([.l[old+$k],.a[old+$k]] | map(select(.!=null) | ascii_downcase) | one) as $v |
            if $v=="true" then .l[$prefix+$k]="true"
            elif $v==null or $v=="false" then . else error("invalid switch") end
        end) |
    # Move a signed cleanup plan as a unit. Never merge partial signatures.
    if .a[old+"uninstall-crds"]!=null and .a[new+"uninstall-crds"]==null then
        reduce ("uninstall-crds","uninstall-crds-signature","uninstall-crds-force-shared","uninstall-crds-after-groups") as $k
            (.; if .a[new+$k]!=null then error("mixed cleanup plan")
                elif .a[old+$k]!=null then .a[new+$k]=.a[old+$k] else . end)
    else . end |
    if $artifact then migrateArtifact else . end |
    if $artifact or any($l|keys[]; startswith(old+"depends-")) then migrateDependencies($spec) else . end |
    {annotations:delta($a;.a),labels:delta($l;.l)} | with_entries(select(.value!={})) |
    select(.!={}) |
    if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else . end |
    {metadata:(. + {resourceVersion:$m.resourceVersion})};
if (.items|type)!="array" then error("invalid AppGroup list") else .items[] end |
.metadata as $m | (try migrate catch {invalid:true}) |
{namespace:($m.namespace // $m.labels["w7panel.com/namespace"]),name:$m.name,patch:.,cluster:($m.namespace==null)}
' "$tmp/groups" > "$tmp/plan"
elif [ "$mode" = --microapps ]; then
    # Menu discovery reads MicroApp metadata directly. Only fill missing keys.
    resource=microapps.w7panel.com
    kube get "$resource" "$@" -o json > "$tmp/microapps"
    jq -c --arg resource "$resource" '
def missing($keys):
    (. // {}) as $src |
    reduce $keys[] as $key ({};
        (if $key=="manifest-type" or $key=="presentation-mode" or $key=="presentation-key"
            then "addon.w7panel.com/" else "w7panel.com/" end + $key) as $new |
        ($src["w7.cc/"+$key]) as $value |
        if $src[$new]==null and $value!=null then .[$new]=$value else . end);
if (.items|type)!="array" then error("invalid MicroApp list") else .items[] end |
.metadata as $m | select($m.deletionTimestamp==null) |
{labels:($m.labels | missing(["group-name","identifie","version","order","presentation-key","menu-location"])),
 annotations:($m.annotations | missing(["manifest-type","presentation-mode"]))} |
with_entries(select(.value!={})) | select(.!={}) |
if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else . end |
{resource:$resource,namespace:$m.namespace,name:$m.name,patch:{metadata:(. + {resourceVersion:$m.resourceVersion})}}
' "$tmp/microapps" > "$tmp/plan"
elif [ "$mode" = --annotations ]; then
    # Only copy annotations consumed by the panel or by Helm lookup. Never
    # patch Pod templates, even when the old keys also exist on Pods.
    for resource in ingresses.networking.k8s.io deployments.apps statefulsets.apps daemonsets.apps jobs.batch cronjobs.batch; do
        kube get "$resource" "$@" -o json > "$tmp/list"
        jq -c --arg resource "$resource" '
def missing($keys; $prefix):
    (. // {}) as $a |
    reduce $keys[] as $key ({};
        (if $key=="tls-route" then "w7panel.com/" else "w7.cc/" end + $key) as $old |
        ($prefix+$key) as $new |
        if $a[$new]==null and $a[$old]!=null then .[$new]=$a[$old] else . end);
def task:
    missing(["custom-hook"]; "addon.w7panel.com/") +
    missing(["job-source","job-source-name","job-source-title","title"]; "w7panel.com/");
def annotations:
    if $resource=="ingresses.networking.k8s.io" then
        missing(["tls-route","deny-delete","require-https","ssl-redirect","ingress-backends"]; "addon.w7panel.com/")
    elif $resource=="jobs.batch" or $resource=="cronjobs.batch" then task
    else missing(["tradition-runtime-config"]; "addon.w7panel.com/") end;
if (.items|type)!="array" then error("invalid resource list") else .items[] end |
.metadata as $m | select($m.deletionTimestamp==null) |
($m.annotations | annotations) as $top |
(if $resource=="cronjobs.batch" then .spec.jobTemplate.metadata.annotations | task else {} end) as $job |
select($top!={} or $job!={}) |
if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else . end |
{metadata:{resourceVersion:$m.resourceVersion}} |
if $top!={} then .metadata.annotations=$top else . end |
if $job!={} then .spec.jobTemplate.metadata.annotations=$job else . end |
{resource:$resource,namespace:$m.namespace,name:$m.name,patch:.}
' "$tmp/list" >> "$tmp/plan"
    done
elif [ "$mode" = --helm-releases ]; then
    # Helm 3 stores labels on the Secret and Chart metadata inside data.release.
    # Keep each revision atomic. Never put the payload in argv or print its values.
    command -v gzip >/dev/null
    command -v base64 >/dev/null
    if [ "$(jq -n '9007199254740993')" != 9007199254740993 ]; then
        echo "Helm migration needs jq with lossless number parsing (jq 1.7+)." >&2
        exit 1
    fi
    kube get secrets "$@" -l owner=helm --field-selector type=helm.sh/release.v1 -o json > "$tmp/secrets"
    jq -c 'if (.items|type)!="array" then error("invalid list") else .items[] end |
        select(.type=="helm.sh/release.v1" and .metadata.labels.owner=="helm" and
            .metadata.deletionTimestamp==null and (.metadata.name|startswith("sh.helm.release.v1."))) |
        {metadata:(.metadata|{name,namespace,labels,resourceVersion}),release:.data.release}' "$tmp/secrets" > "$tmp/plan"

    plan_release() {
        jq -erj '.release' "$tmp/row" > "$tmp/outer" || return 1
        base64 -d < "$tmp/outer" > "$tmp/inner" || return 1
        base64 -d < "$tmp/inner" > "$tmp/compressed" || return 1
        gzip -dc < "$tmp/compressed" > "$tmp/release" || return 1
        jq -ce --slurpfile secret "$tmp/row" '
def one:
    map(select(.!=null and .!="")) | unique |
    if length>1 then error("conflict") else .[0] end;
def move($from;$to):
    if has($from) then
        ([.[$from],.[$to]] | one) as $v | del(.[$from]) |
        if $v==null then . else .[$to]=$v end
    else . end;
def native($key;$field):
    if .annotations|has($key) then
        ([.annotations[$key],.[$field]]|one) as $v | del(.annotations[$key]) |
        if $v==null then . else .[$field]=$v end
    else . end;
def chart:
    (.annotations // {}) as $a |
    if ($a["w7.cc/source"]=="zpk" or $a["w7panel.com/source"]=="zpk" or
        $a["w7.cc/identifie"]!=null or $a["w7.cc/zpk-url"]!=null or
        $a["w7.cc/manifest-type"]!=null or $a["w7.cc/title"]!=null or
        $a["w7panel.com/identifie"]!=null)
    then
        .annotations |= (reduce ("source","identifie","title","static-url","chart-name","repository-url","zpk-url") as $k
            (.;move("w7.cc/"+$k;"w7panel.com/"+$k)) |
            move("w7.cc/manifest-type";"w7panel.com/addon-type") |
            reduce ("core-app","deny-delete","official-app") as $k
                (.;move("w7.cc/"+$k;"addon.w7panel.com/"+$k))) |
        native("w7.cc/logo";"icon") | native("w7.cc/zpk-version";"appVersion") |
        if .annotations["w7panel.com/source"]=="zpk" then
            native("w7panel.com/zpk-url";"home") | del(.annotations["w7.cc/chart-version"])
        else . end
    else . end;
$secret[0].metadata as $m |
if ($m.resourceVersion // "")=="" or (.chart.metadata|type)!="object" or
    .namespace!=$m.namespace or $m.name!=("sh.helm.release.v1."+.name+".v"+(.version|tostring))
then error("invalid revision") else . end |
($m.labels | move("w7.cc/source";"w7panel.com/source") | move("w7.cc/identifie";"w7panel.com/identifie") |
    if .source=="zpk" then move("source";"w7panel.com/source")
    elif .["app.kubernetes.io/created-by"]=="zpk" and .["w7panel.com/identifie"]!=null then
        .["w7panel.com/source"]=([.["w7panel.com/source"],"zpk"]|one)
    else . end |
    if .["w7panel.com/source"]=="zpk" then
        reduce ("group-name","release-name","suffix","create-username","create-role","menu-location") as $k
            (.;move("w7.cc/"+$k;"w7panel.com/"+$k)) |
        del(.["w7.cc/module-name"],.["w7.cc/name"],.["w7.cc/install-id"],.["w7.cc/manifest-version"],
            .["w7.cc/has-build"],.["w7.cc/has-shell"])
    else . end) as $labels |
(reduce (($m.labels+$labels)|keys[]) as $k ({};
    if $m.labels[$k]!=$labels[$k] then .[$k]=$labels[$k] else . end)) as $diff |
(.chart.metadata|chart) as $meta |
{metadata:({resourceVersion:$m.resourceVersion} + (if $diff=={} then {} else {labels:$diff} end)),
 changed:($meta!=.chart.metadata),meta:$meta}
' "$tmp/release" > "$tmp/result" || return 1
        if jq -e .changed "$tmp/result" >/dev/null; then
            jq -ce --slurpfile result "$tmp/result" '.chart.metadata=$result[0].meta' "$tmp/release" > "$tmp/updated" || return 1
            gzip -c < "$tmp/updated" > "$tmp/gz" || return 1
            base64 < "$tmp/gz" > "$tmp/b64" || return 1
            jq -ce --rawfile encoded "$tmp/b64" '{metadata,data:{release:($encoded|gsub("[\r\n]";"")|@base64)}}' "$tmp/result" > "$tmp/patch" || return 1
        else
            jq -ce '{metadata}' "$tmp/result" > "$tmp/patch" || return 1
        fi
    }
elif [ "$mode" = --gateway ]; then
    resource=wasmplugins.extensions.higress.io
    kube get "$resource" "$@" -o json > "$tmp/plugins"
    jq -c --arg resource "$resource" '
def labels($l):
    reduce ("group-name","identifie","release-name","suffix","create-username","create-role","menu-location") as $key ({};
        ("w7.cc/"+$key) as $old | ("w7panel.com/"+$key) as $new |
        if $l[$old]==null then .
        elif $l[$new]!=null and $l[$new]!=$l[$old] then error("conflict")
        else (if $l[$new]==null then .[$new]=$l[$old] else . end) |
            if $key!="group-name" then .[$old]=null else . end end) |
    if $l["app.kubernetes.io/created-by"]=="zpk" then
        reduce ("module-name","name","install-id","manifest-version","has-shell","has-build") as $key (.;
            ("w7.cc/"+$key) as $old | if $l[$old]!=null then .[$old]=null else . end)
    else . end;
def annotations($a; $hasRules):
    reduce ("plugin-support-global","plugin-support-rule") as $key ({};
        ("w7.cc/"+$key) as $old | ("addon.w7panel.com/"+$key) as $new |
        if $a[$old]!=null then
            .[$old]=null | if $a[$new]==null then .[$new]=$a[$old] else . end
        elif $a[$new]==null and $key=="plugin-support-rule" and $hasRules then .[$new]="true"
        else . end) |
    reduce ("w7.cc/plugin-enabled","w7.cc/plugin-disabled-state") as $key
        (.; if $a[$key]!=null then .[$key]=null else . end);
def plan:
    .metadata as $m |
    {labels:labels($m.labels),annotations:annotations($m.annotations; (.spec.matchRules|length)>0)} |
    with_entries(select(.value!={})) | select(.!={}) |
    if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else . end |
    {metadata:(. + {resourceVersion:$m.resourceVersion})};
if (.items|type)!="array" then error("invalid WasmPlugin list") else .items[] end |
select(.kind=="WasmPlugin" and .metadata.deletionTimestamp==null) |
.metadata as $m | (try plan catch {invalid:true}) |
{resource:$resource,namespace:$m.namespace,name:$m.name,patch:.}
' "$tmp/plugins" > "$tmp/plan"
fi
count=0
errors=0
while IFS= read -r row; do
    printf '%s\n' "$row" > "$tmp/row"
    if [ "$mode" = --helm-releases ]; then
        if ! plan_release 2>/dev/null; then
            jq -c '{resource:"secrets",namespace:.metadata.namespace,name:.metadata.name,patch:{invalid:true}}' "$tmp/row" > "$tmp/planned"
        else
            if ! jq -e '.metadata.labels or .data' "$tmp/patch" >/dev/null; then continue; fi
            jq -c --slurpfile patch "$tmp/patch" '{resource:"secrets",namespace:.metadata.namespace,name:.metadata.name,patch:$patch[0]}' "$tmp/row" > "$tmp/planned"
        fi
        mv "$tmp/planned" "$tmp/row"
    fi
    ns=$(jq -er .namespace "$tmp/row")
    name=$(jq -er .name "$tmp/row")
    display="$ns/$name"
    if [ "$mode" != groups ]; then
        resource=$(jq -er .resource "$tmp/row")
        display="$resource $display"
    fi
    if jq -e .patch.invalid "$tmp/row" >/dev/null; then
        echo "SKIP conflicting or invalid metadata $display" >&2
        errors=$((errors+1))
        continue
    fi
    action=PREVIEW
    if "$apply"; then
        jq -e .patch "$tmp/row" > "$tmp/patch"
        set -- -n "$ns"
        if [ "$(jq -r .cluster "$tmp/row")" = true ]; then set --; fi
        if ! kube patch "$resource" "$name" "$@" --type=merge --patch-file "$tmp/patch" >/dev/null 2>&1; then
            echo "FAILED patch $display" >&2
            errors=$((errors+1))
            continue
        fi
        action=UPDATED
    fi
    echo "$action $display"
    jq -r '.patch | paths(type!="object") as $p | select($p[-1]!="resourceVersion" and all($p[]; type=="string")) |
        "  " + ($p[1:-1]|join(".")) + " " + (if getpath($p)==null then "-" else "+" end) + $p[-1]' "$tmp/row"
    count=$((count+1))
done < "$tmp/plan"
if "$apply"; then echo "changed $count errors $errors"; else echo "planned $count errors $errors"; fi
[ "$errors" -eq 0 ]
