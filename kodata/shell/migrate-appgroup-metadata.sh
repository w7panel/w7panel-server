#!/bin/sh
# TODO: 下个大版本删除此脚本，并移除 migrate-legacy-crds.sh 中的自动调用。
# Run on the operator's workstation or in a panel maintenance container.
set -eu
umask 077
usage() {
    echo "Usage: $0 [--context NAME] --all [--apply] (pending upgrade steps, excluding Helm releases)"
    echo "       $0 [--context NAME] [-n NAMESPACE] [--dependencies | --appgroup-flags | --workload-flags | --install-callbacks | --microapps | --gateway | --annotations | --job-labels | --remove-shells | --helm-releases] [--apply] (default: preview AppGroups)"
}
mode=groups
apply=false
namespace=
context=
while [ "$#" -gt 0 ]; do
    case "$1" in
        --all|--dependencies|--appgroup-flags|--workload-flags|--install-callbacks|--microapps|--gateway|--annotations|--job-labels|--remove-shells|--helm-releases) [ "$mode" = groups ] || { usage >&2; exit 2; }; mode=$1 ;;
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

# Isolate each plan, temporary files and namespace from the following steps.
migrate() (
mode=$1
namespace=${2:-}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/appgroup-metadata.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
resource=appgroups.w7panel.com
workload_keys='["nginx-gateway","nginx_vhost_template","image_language","image_version","image_template","system_image_category"]'
if [ -n "$namespace" ]; then set -- -n "$namespace"; else set -- -A; fi
case "$mode" in
    groups|--install-callbacks|--appgroup-flags|--dependencies) appgroups=true ;;
    *) appgroups=false ;;
esac
if "$appgroups"; then
kube get "$resource" "$@" -o json > "$tmp/groups"

: > "$tmp/menus"
if [ "$mode" = --dependencies ]; then
    kube get microapps.w7panel.com "$@" -o json > "$tmp/menus"
fi

# Produce a minimal merge patch per resource. Never pass annotation values
# (including tickets) through command arguments or diagnostics.
jq -c --slurpfile menus "$tmp/menus" \
    --arg mode "$mode" --arg namespace "$namespace" --argjson workloadKeys "$workload_keys" '
def old: "w7.cc/";
def new: "w7panel.com/";
def addon: "addon.w7panel.com/";
def one:
    map(select(. != null and . != "")) | unique |
    if length > 1 then error("conflict") else .[0] end;
def delta($before; $after):
    # Only the dedicated dependency migration removes legacy dependency indexes.
    reduce (($before + $after) | keys[] | select((startswith(old) | not) or ($mode=="--dependencies" and startswith(old+"depends-")))) as $k
        ({}; if $before[$k] != $after[$k] then .[$k] = $after[$k] else . end);
# Upgraded clusters may retain w7.cc/ values from a previous installation.
# The callbacks-only pass must never replay them or refresh unrelated metadata.
def migrateCallbacks:
    if (.a[new+"parent-root"] // .a[old+"parent-root"])=="true" then . else
    .a as $a |
    ["ticket","panel-install-url","notify-installed"] as $keys |
    def attempt($prefix):
        reduce $keys[] as $k ({};
            if $a[$prefix+$k]!=null then .[$k]=$a[$prefix+$k] else . end);
    attempt(new) as $panel |
    (if $mode=="groups" then attempt(old) else {} end) as $legacy |
    (if $panel=={} then $legacy
     elif $legacy!={} and $legacy!=$panel then error("mixed callback sources")
     else $panel end) as $source |
    if $source=={} then . else
        # Do not combine a ticket with a different installation or an extension
        # previously supplied by a manifest under the now reserved prefix.
        reduce $keys[] as $k (.;
            if $a[addon+$k]!=null and $a[addon+$k]!=$source[$k] then error("callback conflict")
            elif $source[$k]!=null then .a[addon+$k]=$source[$k] | del(.a[new+$k])
            else . end)
    end end;
def migrateRuntime($spec; $artifact):
    reduce ("domains","default-domain","ingress-config","ingress-domains",
            "bootstrap-owner","parent-root","helm-sync") as $k
        (.; ([.a[new+$k],.a[old+$k]] | one) as $v |
            if $v == null or ($k=="ingress-config" and ($v=="[]" or $v=="null"))
            then . else .a[new+$k]=$v end) |
    reduce ("parent","identifie") as $k
        (.; ([.l[new+$k],.l[old+$k],.a[old+$k],
              (if $k=="identifie" and $artifact then $spec.identifie else null end)] | one) as $v |
            if $v != null then .l[new+$k]=$v else . end);
def migrateArtifact:
    reduce $workloadKeys[] as $k (.;
        if .a[new+$k]==null and .a[old+$k]!=null then .a[new+$k]=.a[old+$k] else . end);
def dependencyPrefix: new+"depends.appgroup.";
def migrateDependencies($spec):
    .l |= with_entries(select(.key | (startswith(old+"depends-") or startswith(new+"depends-") or startswith(dependencyPrefix)) | not)) |
    reduce ($spec.dependencies // [])[] as $dep (.;
        $dep.name as $name |
        if ($name|type)!="string" or ($name|length)>46 or
           ($name|split(".")|all(.[];test("^[a-z0-9]([a-z0-9-]*[a-z0-9])?$"))|not) or $name==""
        then error("invalid dependency name") else . end |
        .l[dependencyPrefix+$name]="true");
# New labels win, including explicit "false" and empty values. Only the first
# full migration may use retained w7.cc/ keys to populate missing switches.
def migrateFlags:
    reduce ("core-app","deny-delete") as $k (.;
        if .l[new+$k]!=null then .
        elif .l[addon+$k]!=null then
            (.l[addon+$k] | ascii_downcase) as $v |
            if ($v=="true" or $v=="false" or $v=="") then .l[new+$k]=$v
            else error("invalid switch") end
        elif $mode=="groups" then
            ([.l[old+$k],.a[old+$k]] | map(select(.!=null) | ascii_downcase) | one) as $v |
            if $v=="true" then .l[new+$k]="true"
            elif $v==null or $v=="false" then . else error("invalid switch") end
        else . end | del(.l[addon+$k]));
def migrateGroup($spec):
    .a as $a | .l as $l |
    (($spec.install.type // $spec.type) == "zpk" or ($spec.install.zpkUrl // $spec.zpkUrl // "") != "" or
     ($a[old+"zpk-url"] // "") != "" or $l["app.kubernetes.io/created-by"] == "zpk") as $artifact |
    migrateRuntime($spec; $artifact) |
    if (.l[new+"addon-type"] // "")=="" then
        ([$spec.addon.type, .l[old+"manifest-type"], .a[old+"manifest-type"]] | one) as $type |
        if $type != null then .l[new+"addon-type"]=$type else . end
    else . end |
    # Move a signed cleanup plan as a unit. Never merge partial signatures.
    if .a[old+"uninstall-crds"]!=null and .a[new+"uninstall-crds"]==null then
        reduce ("uninstall-crds","uninstall-crds-signature","uninstall-crds-force-shared","uninstall-crds-after-groups") as $k
            (.; if .a[new+$k]!=null then error("mixed cleanup plan")
                elif .a[old+$k]!=null then .a[new+$k]=.a[old+$k] else . end)
    else . end |
    if $artifact then migrateArtifact else . end |
    migrateDependencies($spec);
def migrate($spec):
    .metadata as $m |
    ($m.annotations // {}) as $a | ($m.labels // {}) as $l |
    select($m.deletionTimestamp == null) |
    select($namespace=="" or ($m.namespace // $l[new+"namespace"])==$namespace) |
    {a:$a,l:$l} |
    if $mode=="--dependencies" then migrateDependencies($spec)
    elif $mode=="--install-callbacks" then migrateCallbacks
    elif $mode=="--appgroup-flags" then migrateFlags
    else migrateCallbacks | migrateFlags | migrateGroup($spec) end |
    {annotations:delta($a;.a),labels:delta($l;.l)} | with_entries(select(.value!={})) |
    select(.!={}) |
    if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else . end |
    {metadata:(. + {resourceVersion:$m.resourceVersion})};
def plan($resource; $spec):
    .metadata as $m | (try migrate($spec) catch {invalid:true,invalidDependency:(.=="invalid dependency name")}) |
    {resource:$resource,namespace:($m.namespace // $m.labels[new+"namespace"]),name:$m.name,patch:.,cluster:($m.namespace==null)};
(if (.items|type)!="array" then error("invalid AppGroup list") else .items end) as $groups |
($groups[] | plan("appgroups.w7panel.com"; .spec)),
(if $mode=="--dependencies" then
    if ($menus[0].items | type)!="array" then error("invalid MicroApp list") else . end |
    # Join on both owner name and namespace just like the MicroApp controller.
    (reduce $groups[] as $g ({}; $g.metadata as $m |
        ($m.namespace // $m.labels[new+"namespace"]) as $ns |
        if $m.deletionTimestamp==null and $ns!=null then .[$ns][$m.name]=($g.spec // {}) else . end)) as $owners |
    $menus[0].items[] | .metadata as $m |
    ($m.labels[new+"group-name"] // "") as $name |
    select($name!="" and $m.namespace!=null) |
    $owners[$m.namespace][$name] as $spec | select($spec!=null) |
    plan("microapps.w7panel.com"; $spec)
else empty end)
' "$tmp/groups" > "$tmp/plan"
elif [ "$mode" = --job-labels ]; then
    # The script page selects Jobs by app, group and source. Older applications
    # may have no Install. Only copy explicit Job labels, never scheduling data.
    resource=jobs.batch
    kube get "$resource" "$@" --selector=app -o json > "$tmp/list"
    jq -c --arg namespace "$namespace" --arg resource "$resource" '
def field($map; $key): $map["w7panel.com/"+$key] // $map["w7.cc/"+$key];
if (.items|type)!="array" then error("invalid Job list") else .items[] end |
.metadata as $m | ($m.labels // {}) as $l | ($m.annotations // {}) as $a |
select($m.deletionTimestamp==null and ($namespace=="" or $namespace==$m.namespace)) |
select(($l.app // "")!="" and field($l;"job-source")=="appgroup" and (field($l;"group-name") // "")!="") |
select(($m.ownerReferences // [] | all(.kind!="CronJob")) and $l["w7panel.com/cronjob-uid"]==null) |
select($a["helm.sh/hook"]==null and field($l;"helm-install")!="true" and field($a;"helm-install")!="true" and
       field($a;"skip-appgroup-scheduling")!="true" and field(.spec.template.metadata.annotations;"skip-appgroup-scheduling")!="true") |
select(field($l;"shell-type") as $type | ["install","upgrade","uninstall","requireinstall","helm"] | index($type)==null) |
reduce ("job-source","group-name") as $key ({};
    if $l["w7panel.com/"+$key]==null then .["w7panel.com/"+$key]=$l["w7.cc/"+$key] else . end) |
select(.!={}) |
if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else . end |
{resource:$resource,namespace:$m.namespace,name:$m.name,patch:{metadata:{resourceVersion:$m.resourceVersion,labels:.}}}
' "$tmp/list" > "$tmp/plan"
elif [ "$mode" = --remove-shells ]; then
    # Only ZPK-generated resources shared the AppGroup script list. Never
    # copy script contents into the plan or touch a Pod template.
    for resource in appgroups.w7panel.com deployments.apps microapps.w7panel.com; do
        if [ "$resource" = appgroups.w7panel.com ]; then
            kube get "$resource" "$@" -o json > "$tmp/list"
        else
            kube get "$resource" "$@" --selector=app.kubernetes.io/created-by=zpk,app.kubernetes.io/managed-by-sub=w7panel -o json > "$tmp/list"
        fi
        jq -c --arg resource "$resource" --arg namespace "$namespace" '
if (.items|type)!="array" then error("invalid resource list") else .items[] end |
.metadata as $m |
select($m.deletionTimestamp==null and $m.annotations["w7panel.com/shells"]!=null) |
($m.namespace // $m.labels["w7panel.com/namespace"] // "") as $ns |
select($namespace=="" or $ns==$namespace) |
if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else . end |
{resource:$resource,namespace:$ns,name:$m.name,cluster:($m.namespace==null),
 patch:{metadata:{resourceVersion:$m.resourceVersion,annotations:{"w7panel.com/shells":null}}}}
' "$tmp/list" >> "$tmp/plan"
    done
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
{labels:($m.labels | missing(["group-name","identifie","version","order","presentation-key"])),
 annotations:($m.annotations | missing(["manifest-type","presentation-mode"]))} |
with_entries(select(.value!={})) | select(.!={}) |
if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else . end |
{resource:$resource,namespace:$m.namespace,name:$m.name,patch:{metadata:(. + {resourceVersion:$m.resourceVersion})}}
' "$tmp/microapps" > "$tmp/plan"
elif [ "$mode" = --annotations ] || [ "$mode" = --workload-flags ]; then
    # Only copy annotations consumed by the panel or by Helm lookup. Never
    # patch Pod templates, even when the old keys also exist on Pods.
    for resource in ingresses.networking.k8s.io deployments.apps statefulsets.apps daemonsets.apps jobs.batch cronjobs.batch; do
        if [ "$mode" != --annotations ] && [ "$resource" = ingresses.networking.k8s.io ]; then continue; fi
        kube get "$resource" "$@" -o json > "$tmp/list"
        jq -c --arg resource "$resource" --arg mode "$mode" '
def missing($keys; $prefix):
    (. // {}) as $a |
    reduce $keys[] as $key ({};
        (if $key=="tls-route" then "w7panel.com/" else "w7.cc/" end + $key) as $old |
        ($prefix+$key) as $new |
        if $a[$new]==null and $a[$old]!=null then .[$new]=$a[$old] else . end);
def workloadFlag:
    (. // {}) as $a |
    "w7panel.com/deny-delete" as $key |
    ["addon.w7panel.com/deny-delete","w7.cc/deny-delete"] as $old |
    reduce $old[] as $k ({};
        if $a[$k]==null then . else
            .[$k]=null |
            if $a[$key]!=null or has($key) then . else .[$key]=$a[$k] end
        end);
def annotations:
    if $mode=="--workload-flags" then workloadFlag
    elif $resource=="ingresses.networking.k8s.io" then
        missing(["tls-route","deny-delete","require-https","ssl-redirect","ingress-backends"]; "addon.w7panel.com/")
    elif $resource=="jobs.batch" or $resource=="cronjobs.batch" then
        missing(["custom-hook"]; "addon.w7panel.com/") +
        missing(["job-source","job-source-name","job-source-title","title"]; "w7panel.com/")
    else missing(["tradition-runtime-config"]; "addon.w7panel.com/")
    end;
if (.items|type)!="array" then error("invalid resource list") else .items[] end |
.metadata as $m | select($m.deletionTimestamp==null) |
($m.annotations | annotations) as $top |
(if $resource=="cronjobs.batch" then .spec.jobTemplate.metadata.annotations | annotations else {} end) as $job |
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
            reduce ("core-app","deny-delete") as $k
                (.; if has("w7panel.com/"+$k) then .
                    elif has("addon.w7panel.com/"+$k) then .["w7panel.com/"+$k]=.["addon.w7panel.com/"+$k]
                    else move("w7.cc/"+$k;"w7panel.com/"+$k) end |
                    del(.["addon.w7panel.com/"+$k],.["w7.cc/"+$k]))) |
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
        reduce ("group-name","release-name","suffix","create-username") as $k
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
    reduce ("group-name","identifie","release-name","suffix","create-username") as $key ({};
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
    if ! "$appgroups" || [ "$mode" = --dependencies ]; then
        resource=$(jq -er .resource "$tmp/row")
        display="$resource $display"
    fi
    if jq -e .patch.invalid "$tmp/row" >/dev/null; then
        if jq -e .patch.invalidDependency "$tmp/row" >/dev/null; then
            echo "SKIP invalid dependency name (expected a DNS subdomain of at most 46 characters) $display" >&2
        else
            echo "SKIP conflicting or invalid metadata $display" >&2
        fi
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
)

if [ "$mode" != --all ]; then
    migrate "$mode" "$namespace"
    exit 0
fi

# Completion markers cover the whole cluster. A scoped run must use a single mode.
if [ -n "$namespace" ]; then usage >&2; exit 2; fi
crd=appgroups.w7panel.com
crd_json=$(kube get crd "$crd" -o json)
markers=$(printf '%s' "$crd_json" | jq -ce '.metadata.annotations // {}')
has_marker() {
    printf '%s' "$markers" | jq -e --arg key "w7panel.com/$1-migration-complete" '.[$key] == "true"' >/dev/null
}

run_step() {
    step=$1
    marker=$2
    shift 2
    if has_marker "$marker"; then return 0; fi
    scope=
    if [ "$step" = --gateway ]; then
        gateway=$(kube get crd wasmplugins.extensions.higress.io --ignore-not-found -o name)
        if [ -z "$gateway" ]; then return 0; fi
        scope=higress-system
    fi
    migrate "$step" "$scope"
    if "$apply"; then
        kube annotate crd "$crd" "w7panel.com/$marker-migration-complete=true" "$@" --overwrite >/dev/null
    fi
}

# Completed migrations must not replay retained legacy values.
if has_marker appgroup-metadata; then
    run_step --install-callbacks install-callbacks
    run_step --appgroup-flags appgroup-flags
else
    run_step groups appgroup-metadata w7panel.com/install-callbacks-migration-complete=true w7panel.com/appgroup-flags-migration-complete=true
fi
# Rebuild dependency indexes after menu ownership labels are available.
run_step --microapps microapp-metadata
run_step --dependencies dependency-labels
run_step --gateway gateway-metadata
run_step --annotations application-annotations
run_step --workload-flags workload-flags
run_step --job-labels job-labels
run_step --remove-shells remove-shells
