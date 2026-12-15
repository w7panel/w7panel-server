#!/bin/sh
# TODO: 下个大版本删除此脚本，并移除 migrate-legacy-crds.sh 中的自动调用和迁移标记逻辑。
# Run on the operator's workstation or in a panel maintenance container.
set -eu
umask 077
usage() {
    echo "Usage: $0 [--context NAME] [-n NAMESPACE] [--microapps | --resources | --gateway | --pod-templates | --helm-releases] [--apply] (default: preview all namespaces)"
}
mode=groups
apply=false
namespace=
context=
while [ "$#" -gt 0 ]; do
    case "$1" in
        --microapps|--resources|--gateway|--pod-templates|--helm-releases) [ "$mode" = groups ] || { usage >&2; exit 2; }; mode=$1 ;;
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
workload_keys='["inject-root-ca","nginx-gateway","nginx_vhost_template",
    "tradition-tool-restart-revision","image_language","image_version","image_template","system_image_category"]'
if [ -n "$namespace" ]; then set -- -n "$namespace"; else set -- -A; fi
if [ "$mode" = groups ]; then
kube get "$resource" "$@" -o json > "$tmp/groups"

# Produce a minimal merge patch per resource. Never pass annotation values
# (including tickets) through command arguments or diagnostics.
jq -c --argjson workloadKeys "$workload_keys" '
def old: "w7.cc/";
def new: "w7panel.com/";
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
     else ["install-id","ticket","panel-install-url","notify-installed"] end) as $install |
    reduce ($install[],"domains","default-domain","ingress-config","ingress-domains",
            "shells","bootstrap-owner","parent-root","helm-sync") as $k
        (.; ([.a[new+$k],.a[old+$k],(if $k=="install-id" then .l[old+$k] else null end)] | one) as $v |
            if $v == null or (($k=="shells" or $k=="ingress-config") and ($v=="[]" or $v=="null"))
            then . else .a[new+$k]=$v end) |
    reduce ("parent","identifie") as $k
        (.; ([.l[new+$k],.l[old+$k],.a[new+$k],.a[old+$k],
              (if $k=="identifie" and $artifact then $spec.identifie else null end)] | one) as $v |
            del(.a[new+$k]) |
            if $v != null then .l[new+$k]=$v else . end);
def migrateArtifact($spec; $l):
    reduce ({"icon":"logo","logo":"logo","title":"title","description":"description","zpk-url":"zpkUrl"} | to_entries[]) as $pair
        (.; $pair.key as $k |
            if ((.a[old+$k] // "")!="" or (.a[new+$k] // "")!="") and ($spec[$pair.value] // "")==""
            then error("missing spec field") else del(.a[new+$k]) end) |
    if ($spec.title // "")!="" then del(.a.title) else . end |
    reduce $workloadKeys[] as $k (.; del(.a[new+$k])) |
    if $l["app.kubernetes.io/created-by"]=="zpk" then
        del(.l.app,.a.app) |
        reduce ("name","instance","version","created-by","managed-by-sub") as $k (.; del(.l["app.kubernetes.io/"+$k])) |
        if any(.a|keys[]; startswith("meta.helm.sh/")) then . else del(.l["app.kubernetes.io/managed-by"]) end
    else . end |
    if $l[old+"menu-location"]=="top" then .l |= with_entries(select(.key | startswith("role.w7.cc/") | not)) else . end;
def migrateDependencies($spec):
    .l |= with_entries(select(.key | startswith(new+"depends-") | not)) |
    reduce ($spec.dependencies // [])[] as $dep (.; .l[new+"depends-"+$dep.name]="true");
def migrate:
    .metadata as $m | .spec as $spec |
    ($m.annotations // {}) as $a | ($m.labels // {}) as $l |
    select(($m.deletionTimestamp == null) and $l[new+"resource-type"] != "batch") |
    ($spec.type == "zpk" or ($spec.zpkUrl // "") != "" or
     ($a[old+"zpk-url"] // "") != "" or $l["app.kubernetes.io/created-by"] == "zpk") as $artifact |
    {a:$a,l:$l} | migrateRuntime($spec; $artifact) |
    ([.l[new+"addon-type"], $spec.addon.type, .l[new+"manifest-type"], .l[old+"manifest-type"],
      .a[new+"manifest-type"], .a[old+"manifest-type"]] | one) as $type |
    del(.a[new+"manifest-type"],.l[new+"manifest-type"]) |
    if $type != null then .l[new+"addon-type"]=$type else . end |
    # Helm-restored groups may carry the same switches without a ZPK marker.
    .flags = ((.a[new+"app-attribute"] // "[]") | fromjson) |
    if (.flags|type)!="array" or any(.flags[]; type!="string") then error("invalid flags") else . end |
    .flags as $original |
    reduce ("core-app","deny-delete","official-app") as $k
        (.; ([.l[new+$k],.l[old+$k],.a[old+$k],.a[new+$k],
              (if (.flags|index($k))!=null then "true" else null end)] |
              map(select(.!=null) | ascii_downcase) | one // "") as $v |
            del(.a[new+$k],.l[new+$k]) |
            .flags -= [$k] |
            if $v=="true" then .l[new+$k]="true"
            elif $v=="" or $v=="false" then .
            else error("attribute conflict") end) |
    if .flags==[] then del(.a[new+"app-attribute"])
    elif .flags==$original then . else .a[new+"app-attribute"]=(.flags|tojson) end |
    if $artifact then migrateArtifact($spec; $l) else . end |
    if $artifact or any($l|keys[]; startswith(old+"depends-")) then migrateDependencies($spec) else . end |
    {annotations:delta($a;.a),labels:delta($l;.l)} | with_entries(select(.value!={})) |
    select(.!={}) |
    if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else . end |
    {metadata:(. + {resourceVersion:$m.resourceVersion})};
if (.items|type)!="array" then error("invalid AppGroup list") else .items[] end |
.metadata as $m | (try migrate catch {invalid:true}) |
{namespace:$m.namespace,name:$m.name,patch:.}
' "$tmp/groups" > "$tmp/plan"
elif [ "$mode" = --microapps ]; then
    # Menu discovery reads MicroApp metadata directly. Only fill missing keys.
    resource=microapps.w7panel.com
    kube get "$resource" "$@" -o json > "$tmp/microapps"
    jq -c --arg resource "$resource" '
def missing($keys):
    (. // {}) as $src |
    reduce $keys[] as $key ({};
        ("w7.cc/"+$key) as $old | ("w7panel.com/"+$key) as $new |
        if $src[$new]==null and $src[$old]!=null then .[$new]=$src[$old] else . end);
if (.items|type)!="array" then error("invalid MicroApp list") else .items[] end |
.metadata as $m | select($m.deletionTimestamp==null) |
{labels:($m.labels | missing(["group-name","identifie","version","order","presentation-key","menu-location"])),
 annotations:($m.annotations | missing(["manifest-type","presentation-mode"]))} |
with_entries(select(.value!={})) | select(.!={}) |
if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else . end |
{resource:$resource,namespace:$m.namespace,name:$m.name,patch:{metadata:(. + {resourceVersion:$m.resourceVersion})}}
' "$tmp/microapps" > "$tmp/plan"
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
def switches:
    (.["w7panel.com/app-attribute"] // "[]" | fromjson) as $flags |
    if ($flags|type)!="array" or any($flags[];type!="string") then error("invalid flags") else . end |
    ["core-app","deny-delete","official-app"] as $keys |
    reduce $keys[] as $key (.;
        ("w7panel.com/"+$key) as $new |
        move("w7.cc/"+$key;$new) |
        ([.[$new],(if ($flags|index($key))!=null then "true" else null end)]|one) as $v |
        if $v=="true" then .[$new]="true"
        elif $v==null or $v=="false" then del(.[$new]) else error("invalid flag") end) |
    if ($flags-$keys)==[] then del(.["w7panel.com/app-attribute"])
    elif ($flags-$keys)!=$flags then .["w7panel.com/app-attribute"]=(($flags-$keys)|tojson) else . end;
def chart:
    (.annotations // {}) as $a |
    if ($a["w7.cc/source"]=="zpk" or $a["w7panel.com/source"]=="zpk" or
        $a["w7.cc/identifie"]!=null or $a["w7.cc/zpk-url"]!=null or
        $a["w7.cc/manifest-type"]!=null or $a["w7.cc/title"]!=null or
        $a["w7panel.com/identifie"]!=null or $a["w7panel.com/app-attribute"]!=null)
    then
        .annotations |= (reduce ("source","identifie","title","static-url","chart-name","repository-url","zpk-url") as $k
            (.;move("w7.cc/"+$k;"w7panel.com/"+$k)) |
            move("w7.cc/manifest-type";"w7panel.com/addon-type") |
            move("w7panel.com/manifest-type";"w7panel.com/addon-type") | switches) |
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
else
    resources=deployments.apps,statefulsets.apps,daemonsets.apps,cronjobs.batch
    if [ "$mode" = --resources ]; then
        resources="$resources,services,jobs.batch,microapps.w7panel.com,ingresses.networking.k8s.io,horizontalpodautoscalers.autoscaling,pods,serviceaccounts,persistentvolumeclaims"
    elif [ "$mode" = --gateway ]; then
        resources=wasmplugins.extensions.higress.io
    else
        echo "CAUTION: Pod template changes may trigger rolling updates." >&2
    fi
    kube get "$resources" "$@" -o json > "$tmp/resources"
    if [ "$mode" = --resources ]; then
        # Only metadata of labelled Secrets is needed. Strip payloads at the kubectl boundary.
        kube get secrets "$@" -l w7.cc/identifie -o 'go-template={{range .items}}{{if ne .type "helm.sh/release.v1"}}{{printf "%s\t%s\t%s" .metadata.namespace .metadata.name .metadata.resourceVersion}}{{range $key,$value := .metadata.labels}}{{if or (eq $key "w7.cc/identifie") (eq $key "w7panel.com/identifie")}}{{printf "\t%s=%s" $key $value}}{{end}}{{end}}{{"\n"}}{{end}}{{end}}' > "$tmp/ids"
        jq -Rn '[inputs | split("\t") | if length<4 or length>5 then error("invalid metadata") else
            {kind:"Secret",metadata:{namespace:.[0],name:.[1],resourceVersion:.[2],labels:(.[3:]|map(split("=")|{key:.[0],value:.[1]})|from_entries)}} end]' < "$tmp/ids" > "$tmp/secret-ids"
        jq --slurpfile ids "$tmp/secret-ids" '.items += $ids[0]' "$tmp/resources" > "$tmp/combined"
        mv "$tmp/combined" "$tmp/resources"
    fi
    jq -c --arg mode "$mode" --argjson workloadKeys "$workload_keys" '
def patchAnnotations($labels; $kind; $owned):
    (. // {}) as $a |
    ((if $kind=="WasmPlugin" then ["plugin-support-global","plugin-support-rule"]
    elif $kind=="Ingress" then ["ingress-backends","deny-delete","require-https","ssl-redirect"]
    elif $kind=="PersistentVolumeClaim" then []
    elif $kind=="Pod" then $workloadKeys
    elif $kind=="MicroApp" and ( $owned | not ) then ["manifest-type","presentation-mode"]
    elif $owned then ["title","deploy-title","icon","bindings","static-url",
        "identifie","manifest-type","presentation-mode","create-by-user","helm-install",
        "custom-hook","tradition-runtime-config","domains","default-domain","ingress-domains","ingress-config","shells"]
    else ["title"] end) +
    (if (["Deployment","DaemonSet","StatefulSet","Job","CronJob"]|index($kind))!=null
    then $workloadKeys else [] end)) | unique as $keys |
    reduce $keys[] as $k ({};
        ("w7.cc/"+$k) as $old | ("w7panel.com/"+$k) as $new |
        (if $k=="title" then [$old,"w7.cc.app/title"] else [$old] end) as $aliases |
        reduce $aliases[] as $src (.;
            if $k=="inject-root-ca" then
                if $a[$new]!=null and $a[$src]!=null and $a[$new]!=$a[$src] then error("conflict")
                elif $a[$new]==null and $a[$src]!=null then .[$new]=$a[$src]
                elif $a[$src]==null and $a[$new]!=null then .[$src]=$a[$new]
                else . end
            elif $a[$src]==null then .
            elif ((.[$new] // $a[$new] // $a[$src]) != $a[$src]) then error("conflict")
            else (if $k=="manifest-type" then . else .[$src]=null end) |
                if $a[$new]==null then .[$new]=$a[$src] else . end end)) |
    if $kind=="MicroApp" then
        if $a["w7.cc/version"]!=null and $a["w7.cc/version"]==($labels["w7.cc/version"] // $labels["w7panel.com/version"])
        then .["w7.cc/version"]=null else . end
    else . end |
    if $owned and (["WasmPlugin","Ingress","ServiceAccount","Pod","PersistentVolumeClaim"]|index($kind))==null then
        reduce ("ports","front-type","ingress-selector-name","ticket","panel-install-url","sa-name",
            "zpk-url","install-id","description","release-name","app","has-build","hide","shell-type",
            "core-app","official-app","parent") as $key
            (.; if $a["w7.cc/"+$key]!=null then .["w7.cc/"+$key]=null else . end)
    else . end;
def patchLabels($kind; $preserve):
    (. // {}) as $labels |
    (["group-name","identifie","release-name","suffix","create-username","create-role","menu-location"] +
        (if $kind=="PersistentVolumeClaim" then ["storage-owner"] else [] end) +
        (if $kind=="MicroApp" then ["version","order","presentation-key"] else [] end) +
        (if (["Job","CronJob","Pod"]|index($kind))!=null then ["shell-type","helm-install"] else [] end)) as $keys |
    reduce $keys[] as $key ({};
        ("w7.cc/"+$key) as $old | ("w7panel.com/"+$key) as $new |
        (($kind=="Pod" or $mode=="--pod-templates") and ($key=="group-name" or $key=="identifie")) as $dual |
        if $dual and $labels[$old]==null and $labels[$new]!=null then .[$old]=$labels[$new]
        elif $labels[$old]==null then .
        elif ($labels[$new] // $labels[$old])!=$labels[$old] then error("conflict")
        else (if $labels[$new]==null then .[$new]=$labels[$old] else . end) |
            if $key!="group-name" and $dual==false and ($preserve|index($old))==null then .[$old]=null else . end end) |
    if $labels["app.kubernetes.io/created-by"]=="zpk" then
        reduce ("module-name","name","install-id","manifest-version","has-shell","has-build") as $key
            (.; ("w7.cc/"+$key) as $old |
             if $labels[$old]!=null and ($preserve|index($old))==null then .[$old]=null else . end)
    else . end;
def affinity:
    walk(if type=="object" and (.matchExpressions|type)=="array" then
        .matchExpressions |= map(if .key=="w7.cc/group-name" or .key=="w7.cc/identifie"
            then .key |= sub("^w7[.]cc/";"w7panel.com/") else . end)
        else . end);
def plan:
    .metadata as $m | ($m.labels // {}) as $l | .kind as $kind |
    select($m.deletionTimestamp==null and .type!="helm.sh/release.v1") |
    ($l["w7.cc/group-name"] // $l["w7panel.com/group-name"]) as $group |
    ($l["w7.cc/identifie"] // $l["w7panel.com/identifie"]) as $id |
    ($l["app.kubernetes.io/created-by"]=="zpk" or ($group!=null and $id!=null) or
        $l["w7.cc/job-source"]=="appgroup") as $owned |
    select($kind=="Ingress" or $kind=="WasmPlugin" or $kind=="PersistentVolumeClaim" or
        $m.annotations["w7panel.com/inject-root-ca"]!=null or
        any(($m.annotations // {})|keys[]; . as $key | any($workloadKeys[]; $key=="w7.cc/"+.)) or
        ($mode=="--pod-templates" and ((.spec.template // .spec.jobTemplate.spec.template).metadata |
          any(((.labels // {})+(.annotations // {}))|keys[]; startswith("w7.cc/") or .=="w7panel.com/group-name" or .=="w7panel.com/identifie" or .=="w7panel.com/inject-root-ca"))) or
        $owned or $group!=null or $id!=null or $l["w7.cc/suffix"]!=null or $l["w7.cc/release-name"]!=null or
        (($kind=="Job" or $kind=="CronJob") and
            any(($m,.spec.jobTemplate.metadata); .labels["w7.cc/job-source"]!=null or .annotations["w7.cc/job-source"]!=null))) |
    (if $mode=="--pod-templates" then
        if $kind=="CronJob" then [["spec","jobTemplate","spec","template"]]
        elif (["Deployment","DaemonSet","StatefulSet"]|index($kind))!=null then [["spec","template"]]
        else [] end
    else [[]] + (if $kind=="CronJob" then [["spec","jobTemplate"]] else [] end) end) as $paths |
    . as $obj | reduce $paths[] as $base ({};
        ($obj|getpath($base)) as $target |
        ($base+["metadata"]) as $path |
        # Never detach an existing Pod from its controller. Keep selector keys
        # on templates when an immutable selector still requires them.
        (if $kind=="Pod" then ($l|keys)
        elif $mode=="--pod-templates" then
            (($obj.spec.selector.matchLabels // {}|keys) + [$obj.spec.selector.matchExpressions[]?.key])
        else [] end) as $preserve |
        ($target.metadata.labels | patchLabels($kind;$preserve)) as $labels |
        (if $kind=="Secret" or $kind=="ServiceAccount" then {}
         else $target.metadata.annotations | patchAnnotations($l;$kind;$owned) end) as $annotations |
        (if $labels=={} then . else setpath($path+["labels"];$labels) end) |
        (if $annotations=={} then . else setpath($path+["annotations"];$annotations) end) |
        if $mode=="--pod-templates" and $target.spec.affinity.podAffinity!=null then
            $target.spec.affinity.podAffinity as $old | ($old|affinity) as $new |
            if $old==$new then . else setpath($base+["spec","affinity","podAffinity"];$new) end
        else . end) |
    select(.!={}) | if ($m.resourceVersion // "")=="" then error("missing version")
    else .metadata.resourceVersion=$m.resourceVersion end;
if (.items|type)!="array" then error("invalid list") else .items[] end |
.metadata as $m | ({"Deployment":"deployments.apps","DaemonSet":"daemonsets.apps",
    "PersistentVolumeClaim":"persistentvolumeclaims","Pod":"pods","Ingress":"ingresses.networking.k8s.io","WasmPlugin":"wasmplugins.extensions.higress.io",
    "HorizontalPodAutoscaler":"horizontalpodautoscalers.autoscaling","Secret":"secrets","ServiceAccount":"serviceaccounts",
    "StatefulSet":"statefulsets.apps","Service":"services","Job":"jobs.batch",
    "CronJob":"cronjobs.batch","MicroApp":"microapps.w7panel.com"}[.kind]) as $resource |
select($resource!=null) | (try plan catch {invalid:true}) |
{resource:$resource,namespace:$m.namespace,name:$m.name,patch:.}
' "$tmp/resources" > "$tmp/plan"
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
        if ! kube patch "$resource" "$name" -n "$ns" --type=merge --patch-file "$tmp/patch" >/dev/null 2>&1; then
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
