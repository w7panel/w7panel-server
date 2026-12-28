#!/bin/sh
# Offline fake kubectl, including an optimistic concurrency failure.
set -eu
script=$(dirname "$0")/migrate-appgroup-metadata.sh
export TMPDIR
TMPDIR=$(mktemp -d)
trap 'rm -rf "$TMPDIR"' EXIT
export KUBECTL="$TMPDIR/kubectl"
cat > "$KUBECTL" <<'FAKE'
#!/bin/sh
set -eu
echo "$*" >> "$TMPDIR/calls"
if [ "$1" = --context ]; then shift 2; fi
case "$1" in
    get)
        if [ -d "$TMPDIR/annotations" ]; then
            cat "$TMPDIR/annotations/$2"
        elif [ "$2" = microapps.w7panel.com ] && [ -f "$TMPDIR/menus" ]; then
            cat "$TMPDIR/menus"
        else
            cat "$TMPDIR/list"
        fi ;;
    patch)
        target=$3
        while [ "$1" != --patch-file ]; do shift; done
        cp "$2" "$TMPDIR/patch"
        cp "$2" "$TMPDIR/patch-$target"
        if [ -f "$TMPDIR/conflict" ]; then echo private-fixture >&2; exit 1; fi
        ;;
esac
FAKE
chmod +x "$KUBECTL"
cat > "$TMPDIR/list" <<'JSON'
{"items":[
 {"metadata":{"name":"shop","namespace":"tenant","resourceVersion":"23",
  "annotations":{"w7.cc/core-app":"true","w7.cc/deny-delete":"true","w7.cc/official-app":"false",
   "w7.cc/icon":"old","w7.cc/zpk-url":"old","w7.cc/ticket":"private-fixture","w7.cc/domains":"[]",
   "w7.cc/manifest-type":"docker","example.org/keep":"yes","w7.cc/custom":"preserve","w7.cc/start-params":"[]",
   "w7.cc/ports":"[8080]","w7.cc/front-type":"[1]","w7.cc/bindings":"[{}]","w7.cc/static-url":"old",
   "w7panel.com/static-url":"current","w7.cc/sa-name":"app","w7.cc/create-by-user":"alice",
   "w7.cc/ingress-selector-name":"default","title":"legacy","app":"shop",
   "w7.cc/inject-root-ca":"true","w7.cc/image_version":"001","w7.cc/nginx-gateway":"true",
   "w7panel.com/image_version":"002","w7panel.com/nginx-gateway":"true","w7panel.com/custom":"keep"},
  "labels":{"w7.cc/manifest-type":"docker","w7.cc/depends-old":"true","w7.cc/custom":"original","example.org/keep":"yes",
   "w7.cc/name":"shop-a","w7.cc/manifest-version":"3","w7.cc/has-shell":"true","w7.cc/has-build":"true",
   "w7.cc/create-username":"alice","w7.cc/create-role":"admin","w7.cc/menu-location":"top","role.w7.cc/admin":"true","app":"shop",
   "app.kubernetes.io/name":"shop","app.kubernetes.io/instance":"shop","app.kubernetes.io/version":"1.2.3",
   "app.kubernetes.io/created-by":"zpk","app.kubernetes.io/managed-by":"Helm","app.kubernetes.io/managed-by-sub":"w7panel"}},
  "spec":{"type":"zpk","identifie":"shop","logo":"icon","zpkUrl":"repo","dependencies":[{"name":"db"}]}},
 {"metadata":{"name":"custom","namespace":"tenant","annotations":{"w7.cc/icon":"old"}},"spec":{"type":"custom"}}
]}
JSON
run() { sh "$script" "$@" >>"$TMPDIR/log" 2>&1; }
run --context local -n tenant || { cat "$TMPDIR/log"; exit 1; }
grep -q 'planned 1 errors 0' "$TMPDIR/log"
grep -q -- '--context local get appgroups.w7panel.com -n tenant' "$TMPDIR/calls"
test ! -f "$TMPDIR/patch"
run --apply
jq -e 'keys==["metadata"] and .metadata.resourceVersion=="23" and
  .metadata.labels["w7panel.com/identifie"]=="shop" and
  .metadata.annotations["addon.w7panel.com/ticket"]=="private-fixture" and
  .metadata.labels["w7panel.com/addon-type"]=="docker" and
  .metadata.labels["w7panel.com/core-app"]=="true" and
  .metadata.labels["w7panel.com/deny-delete"]=="true" and
  .metadata.labels["addon.w7panel.com/official-app"]==null and
  .metadata.annotations["addon.w7panel.com/app-attribute"]==null and
  .metadata.labels["w7panel.com/depends.appgroup.db"]=="true" and
  all((.metadata.labels,.metadata.annotations)|keys[]; startswith("w7.cc/")|not)' "$TMPDIR/patch" >/dev/null
touch "$TMPDIR/conflict"
if run --apply; then exit 1; fi
grep -q 'FAILED patch tenant/shop' "$TMPDIR/log"
rm "$TMPDIR/conflict"
jq --slurpfile patch "$TMPDIR/patch" '.items[0].metadata |=
    ((. * $patch[0].metadata) | .annotations |= with_entries(select(.value!=null)) |
     .labels |= with_entries(select(.value!=null)))' "$TMPDIR/list" > "$TMPDIR/updated"
jq -e --slurpfile original "$TMPDIR/list" '
    def legacy: with_entries(select(.key|startswith("w7.cc/")));
    def appLabels: with_entries(select(.key|startswith("app.kubernetes.io/")));
    $original[0].items[0].metadata as $before | .items[0].metadata |
    (.labels|appLabels)==($before.labels|appLabels) and
    (.annotations|legacy)==($before.annotations|legacy) and (.labels|legacy)==($before.labels|legacy) and
    .annotations["example.org/keep"]=="yes" and .labels["example.org/keep"]=="yes" and
    .annotations["w7panel.com/custom"]=="keep" and
    .annotations["w7.cc/start-params"]=="[]" and .annotations["w7panel.com/start-params"]==null and
    .annotations["addon.w7panel.com/start-params"]==null and
    .annotations["w7panel.com/static-url"]=="current" and
    .annotations.title=="legacy" and .annotations.app=="shop" and .labels.app=="shop" and
    .labels["role.w7.cc/admin"]=="true" and
    (.annotations | has("w7panel.com/ports") or has("w7panel.com/bindings") | not) and
    (.labels | has("w7panel.com/name") or has("w7panel.com/has-build") | not) and
    .annotations["w7panel.com/icon"]==null and .annotations["w7panel.com/zpk-url"]==null and
    .annotations["w7panel.com/inject-root-ca"]==null and .annotations["w7panel.com/image_version"]=="002" and
    .annotations["w7panel.com/nginx-gateway"]=="true"' "$TMPDIR/updated" >/dev/null
mv "$TMPDIR/updated" "$TMPDIR/list"
rm "$TMPDIR/patch"
run --apply
grep -q 'changed 0 errors 0' "$TMPDIR/log"
jq '.items[0].metadata.annotations["w7.cc/ticket"]="different"' "$TMPDIR/list" > "$TMPDIR/updated"
mv "$TMPDIR/updated" "$TMPDIR/list"
if run --apply; then exit 1; fi
grep -q 'SKIP conflicting' "$TMPDIR/log"
test ! -f "$TMPDIR/patch"
if grep -q private-fixture "$TMPDIR/log" "$TMPDIR/calls"; then exit 1; fi
cat > "$TMPDIR/list" <<'JSON'
{"items":[
 {"metadata":{"name":"shop","namespace":"tenant","resourceVersion":"24",
  "labels":{"w7.cc/manifest-type":"docker","w7.cc/core-app":"true","addon.w7panel.com/core-app":"false"},
  "annotations":{"w7.cc/official-app":"true","w7.cc/uninstall-crds":"plan","w7.cc/uninstall-crds-signature":"signed",
                 "addon.w7panel.com/app-attribute":"[\"deny-delete\",\"extra\"]"}}},
 {"metadata":{"name":"batch","namespace":"tenant","resourceVersion":"25",
  "labels":{"w7panel.com/resource-type":"batch","w7.cc/deny-delete":"true"}}},
 {"metadata":{"name":"intermediate","namespace":"tenant","resourceVersion":"26",
  "labels":{"w7panel.com/manifest-type":"docker","w7panel.com/core-app":"true"},
  "annotations":{"w7panel.com/app-attribute":"[\"deny-delete\"]","w7panel.com/parent":"suite"}}}
]}
JSON
run --apply
jq -e '.metadata == {resourceVersion:"24",labels:{"w7panel.com/addon-type":"docker","w7panel.com/core-app":"false","addon.w7panel.com/core-app":null},
    annotations:{"w7panel.com/uninstall-crds":"plan","w7panel.com/uninstall-crds-signature":"signed"}}' "$TMPDIR/patch-shop" >/dev/null
jq -e '.metadata.labels=={"w7panel.com/deny-delete":"true"}' "$TMPDIR/patch-batch" >/dev/null
test ! -f "$TMPDIR/patch-intermediate"
# Historical type-only AppGroups must not undergo artifact cleanup.
cat > "$TMPDIR/list" <<'JSON'
{"items":[{"metadata":{"name":"restored","namespace":"tenant","resourceVersion":"25",
 "annotations":{"w7.cc/manifest-type":"app-plugin","w7.cc/icon":"keep","w7.cc/deny-delete":"true"}}, "spec":{"type":"helm","identifie":"restored"}}]}
JSON
run --apply
jq -e '.metadata == {resourceVersion:"25",
    labels:{"w7panel.com/addon-type":"app-plugin","w7panel.com/deny-delete":"true"}}' "$TMPDIR/patch" >/dev/null
cat > "$TMPDIR/list" <<'JSON'
{"items":[{"metadata":{"name":"addon","namespace":"tenant","resourceVersion":"26"},
 "spec":{"addon":{"type":"system-image"}}}]}
JSON
run --apply
jq -e '.metadata == {resourceVersion:"26",labels:{"w7panel.com/addon-type":"system-image"}}' "$TMPDIR/patch" >/dev/null
rm "$TMPDIR/patch"
jq '.items[0].metadata.labels={"w7panel.com/addon-type":"system-image"}' "$TMPDIR/list" > "$TMPDIR/updated"
mv "$TMPDIR/updated" "$TMPDIR/list"
run --apply
test ! -f "$TMPDIR/patch"
jq '.items[0].metadata.annotations={"w7.cc/manifest-type":"tradition"}' "$TMPDIR/list" > "$TMPDIR/updated"
mv "$TMPDIR/updated" "$TMPDIR/list"
# A later upgrade can change addon-type without rewriting retained legacy keys.
run --apply
test ! -f "$TMPDIR/patch"
jq 'del(.items[0].metadata.labels["w7panel.com/addon-type"])' "$TMPDIR/list" > "$TMPDIR/updated"
mv "$TMPDIR/updated" "$TMPDIR/list"
if run --apply; then exit 1; fi
grep -q "SKIP conflicting or invalid metadata tenant/addon" "$TMPDIR/log"
test ! -f "$TMPDIR/patch"
# Parent and runtime metadata can also exist without a repository URL.
cat > "$TMPDIR/list" <<'JSON'
{"items":[{"metadata":{"name":"child","namespace":"tenant","resourceVersion":"27",
  "labels":{"w7.cc/parent":"suite","w7.cc/identifie":"demo","w7.cc/install-id":"abc","w7.cc/depends-stale":"true"},
  "annotations":{"w7.cc/default-domain":"site","w7.cc/domains":"[]","w7.cc/notify-installed":"true",
    "w7.cc/shells":"[{}]","w7.cc/ingress-config":"{}","w7.cc/ingress-domains":"[]","w7.cc/panel-install-url":"url",
    "w7.cc/ticket":"private-fixture","w7.cc/icon":"keep"}},
  "spec":{"type":"helm","dependencies":[{"name":"db"}]}}]}
JSON
run --apply
jq -e '.metadata |
    .labels["w7panel.com/parent"]=="suite" and .labels["w7panel.com/identifie"]=="demo" and
    .labels["w7panel.com/depends.appgroup.db"]=="true" and (.labels|has("w7.cc/depends-stale")|not) and
    (.annotations|has("w7panel.com/install-id")|not) and .annotations["addon.w7panel.com/ticket"]=="private-fixture" and
    .annotations["addon.w7panel.com/notify-installed"]=="true" and (.annotations | has("w7panel.com/default-domain") | not) and
    (.annotations | has("w7panel.com/domains") | not) and (.annotations | has("w7panel.com/shells") | not) and
    .annotations["w7panel.com/ingress-config"]=="{}" and .annotations["w7panel.com/ingress-domains"]=="[]" and
    .annotations["addon.w7panel.com/panel-install-url"]=="url" and (.annotations|has("w7.cc/icon")|not) and
    all((.labels,.annotations)|keys[]; startswith("w7.cc/")|not)' "$TMPDIR/patch" >/dev/null
cat > "$TMPDIR/list" <<'JSON'
{"items":[
 {"metadata":{"name":"parent","namespace":"tenant","resourceVersion":"28",
   "labels":{"w7.cc/install-id":"previous"},
   "annotations":{"w7.cc/parent-root":"true","w7.cc/ticket":"private-fixture","w7.cc/notify-installed":"true",
   "w7.cc/panel-install-url":"previous","w7.cc/install-id":"previous"}},"spec":{"type":"custom"}},
 {"metadata":{"name":"newer","namespace":"tenant","resourceVersion":"29",
   "annotations":{"w7panel.com/image_language":"php","w7panel.com/system_image_category":"linux",
   "w7panel.com/nginx_vhost_template":"template","w7panel.com/tradition-tool-restart-revision":"4",
   "w7panel.com/image_template":"image","w7panel.com/inject-root-ca":"true","example.org/keep":"yes"}},
   "spec":{"type":"zpk"}}
]}
JSON
run --apply
jq -e '.metadata=={resourceVersion:"28",annotations:{"w7panel.com/parent-root":"true"}}' "$TMPDIR/patch-parent" >/dev/null
# Application annotations already using the current prefix must remain untouched.
test ! -f "$TMPDIR/patch-newer"
if grep -q private-fixture "$TMPDIR/log" "$TMPDIR/calls"; then exit 1; fi
# A cluster that has already migrated must use only w7panel.com as the source.
cat > "$TMPDIR/list" <<'JSON'
{"items":[
 {"metadata":{"name":"tenant.callbacks","resourceVersion":"30",
   "labels":{"w7panel.com/namespace":"tenant","w7.cc/manifest-type":"docker"},
   "annotations":{"w7.cc/ticket":"stale","w7.cc/notify-installed":"true",
   "w7panel.com/ticket":"private-fixture","w7panel.com/notify-installed":"false",
   "w7panel.com/panel-install-url":"https://panel.example.test","w7panel.com/addon-record":"keep"}}},
 {"metadata":{"name":"history","namespace":"tenant","resourceVersion":"31","annotations":{"w7.cc/ticket":"stale"}}},
 {"metadata":{"name":"aggregate","namespace":"tenant","resourceVersion":"32",
   "annotations":{"w7panel.com/parent-root":"true","w7panel.com/ticket":"ignored"}}},
 {"metadata":{"name":"deleting-callback","namespace":"tenant","resourceVersion":"33",
   "deletionTimestamp":"2026-12-15T00:00:00Z","annotations":{"w7panel.com/ticket":"ignored"}}}
]}
JSON
run --install-callbacks
test ! -e "$TMPDIR/patch-tenant.callbacks"
run --install-callbacks -n other --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'
test ! -e "$TMPDIR/patch-tenant.callbacks"
run --install-callbacks --apply
jq -e '.metadata == {resourceVersion:"30",annotations:{
    "addon.w7panel.com/ticket":"private-fixture","addon.w7panel.com/notify-installed":"false",
    "addon.w7panel.com/panel-install-url":"https://panel.example.test",
    "w7panel.com/ticket":null,"w7panel.com/notify-installed":null,"w7panel.com/panel-install-url":null}}' "$TMPDIR/patch-tenant.callbacks" >/dev/null
grep -q 'patch appgroups.w7panel.com tenant.callbacks --type=merge' "$TMPDIR/calls"
tail -1 "$TMPDIR/log" | grep -q 'changed 1 errors 0'
jq --slurpfile patch "$TMPDIR/patch-tenant.callbacks" '.items[0].metadata.annotations |=
    ((. + $patch[0].metadata.annotations) | with_entries(select(.value!=null)))' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
run --install-callbacks --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'
jq '.items[0].metadata.annotations["w7panel.com/ticket"]="another"' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
if run --install-callbacks --apply; then exit 1; fi
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 1'
if grep -q private-fixture "$TMPDIR/log" "$TMPDIR/calls"; then exit 1; fi
# A receipt by itself must not be paired with a ticket from another generation.
cat > "$TMPDIR/list" <<'JSON'
{"items":[{"metadata":{"name":"mixed","namespace":"tenant","resourceVersion":"34",
  "annotations":{"w7panel.com/ticket":"private-fixture","w7.cc/notify-installed":"true"}}}]}
JSON
if run --apply; then exit 1; fi
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 1'
test ! -e "$TMPDIR/patch-mixed"
# Only the two AppGroup labels are in scope. Do not re-enable a retained
# w7.cc/ switch, copy addon annotations or override explicit panel values.
cat > "$TMPDIR/list" <<'JSON'
{"items":[
 {"metadata":{"name":"tenant.app","resourceVersion":"35","labels":{"w7panel.com/namespace":"tenant",
  "addon.w7panel.com/core-app":"true","addon.w7panel.com/deny-delete":"true",
  "w7panel.com/core-app":"false","w7.cc/manifest-type":"docker"},"annotations":{"w7panel.com/ticket":"private-fixture"}}},
 {"metadata":{"name":"disabled","namespace":"tenant","resourceVersion":"36",
  "labels":{"addon.w7panel.com/deny-delete":"true","w7panel.com/deny-delete":""}}},
 {"metadata":{"name":"history","namespace":"tenant","resourceVersion":"37",
  "labels":{"w7.cc/core-app":"true"},"annotations":{"addon.w7panel.com/deny-delete":"true"}}},
 {"metadata":{"name":"deleting","namespace":"tenant","resourceVersion":"38",
  "deletionTimestamp":"2026-12-15T00:00:00Z","labels":{"addon.w7panel.com/core-app":"true"}}}
]}
JSON
run --appgroup-flags
tail -1 "$TMPDIR/log" | grep -q 'planned 2 errors 0'
test ! -f "$TMPDIR/patch-tenant.app"
run --appgroup-flags -n other --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'
run --appgroup-flags --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 2 errors 0'
jq -e '.metadata=={resourceVersion:"35",labels:{"addon.w7panel.com/core-app":null,
    "addon.w7panel.com/deny-delete":null,"w7panel.com/deny-delete":"true"}}' "$TMPDIR/patch-tenant.app" >/dev/null
jq -e '.metadata=={resourceVersion:"36",labels:{"addon.w7panel.com/deny-delete":null}}' "$TMPDIR/patch-disabled" >/dev/null
jq --slurpfile a "$TMPDIR/patch-tenant.app" --slurpfile b "$TMPDIR/patch-disabled" '
    .items[0].metadata.labels += $a[0].metadata.labels |
    .items[1].metadata.labels += $b[0].metadata.labels |
    .items[].metadata.labels |= with_entries(select(.value!=null))' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
run --appgroup-flags --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'
# The owner is cluster-scoped. Only MicroApps in the owner's namespace may inherit its dependencies.
cat > "$TMPDIR/list" <<'JSON'
{"items":[{"metadata":{"name":"team.plugin","resourceVersion":"41","labels":{"w7panel.com/namespace":"team",
 "w7panel.com/depends-old":"true","w7.cc/depends-old":"true","w7panel.com/depends.appgroup.stale":"true",
 "w7panel.com/depends.service.mysql":"true","addon.w7panel.com/core-app":"true","example.org/keep":"true"}},
 "spec":{"dependencies":[{"name":"team.mysql"},{"name":"team.xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}]}}]}
JSON
cat > "$TMPDIR/menus" <<'JSON'
{"items":[
 {"metadata":{"name":"plugin-menu","namespace":"team","resourceVersion":"42",
   "labels":{"w7panel.com/group-name":"team.plugin","w7panel.com/depends-old":"true"}}},
 {"metadata":{"name":"other","namespace":"other","labels":{"w7panel.com/group-name":"team.plugin"}}},
 {"metadata":{"name":"orphan","namespace":"team","labels":{"w7panel.com/group-name":"team.other","w7.cc/depends-old":"true"}}},
 {"metadata":{"name":"gone","namespace":"team","deletionTimestamp":"2026-12-15T00:00:00Z","labels":{"w7panel.com/group-name":"team.plugin"}}}
]}
JSON
run --dependencies
tail -1 "$TMPDIR/log" | grep -q 'planned 2 errors 0'
run --dependencies -n other --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'
test ! -f "$TMPDIR/patch-team.plugin" && test ! -f "$TMPDIR/patch-plugin-menu"
run --dependencies --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 2 errors 0'
grep -q 'patch appgroups.w7panel.com team.plugin --type=merge' "$TMPDIR/calls"
grep -q 'patch microapps.w7panel.com plugin-menu -n team --type=merge' "$TMPDIR/calls"
for file in list menus; do
    name=$(jq -r '.items[0].metadata.name' "$TMPDIR/$file")
    jq -e --arg file "$file" '
        {"w7panel.com/depends-old":null, "w7panel.com/depends.appgroup.team.mysql":"true",
         "w7panel.com/depends.appgroup.team.xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx":"true"} as $common |
        if $file=="list" then . == {metadata:{resourceVersion:"41",labels:($common + {
            "w7.cc/depends-old":null, "w7panel.com/depends.appgroup.stale":null})}}
        else . == {metadata:{resourceVersion:"42",labels:$common}} end' "$TMPDIR/patch-$name" >/dev/null
    jq --slurpfile patch "$TMPDIR/patch-$name" '.items[0].metadata.labels |=
        ((. + $patch[0].metadata.labels) | with_entries(select(.value!=null)))' "$TMPDIR/$file" > "$TMPDIR/new"
    mv "$TMPDIR/new" "$TMPDIR/$file"
done
run --dependencies --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'
# A 47-character dependency cannot fit. Never remove an existing label on that object.
jq '.items[0].spec.dependencies[1].name += "x" |
    .items[0].metadata.labels["w7panel.com/depends-old"]="true"' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
if run --dependencies --apply; then exit 1; fi
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 2'
grep -q 'SKIP invalid dependency name .*46 characters.*team.plugin' "$TMPDIR/log"
jq '.items[0].spec.dependencies = [{"name":"invalid/name"}]' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
if run --dependencies --apply; then exit 1; fi
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 2'
rm "$TMPDIR/menus"
# Retired modes must fail before accessing any cluster resource.
rm "$TMPDIR/patch"
cp "$TMPDIR/calls" "$TMPDIR/before"
for mode in --resources --pod-templates --start-params; do
    if run "$mode" --apply; then exit 1; else test "$?" -eq 2; fi
done
cmp "$TMPDIR/before" "$TMPDIR/calls"
cat > "$TMPDIR/list" <<'JSON'
{"items":[{"kind":"WasmPlugin","metadata":{"name":"plugin","namespace":"higress-system","resourceVersion":"53",
 "labels":{"w7.cc/group-name":"demo"},"annotations":{"w7.cc/plugin-enabled":"true","w7.cc/plugin-disabled-state":"false","w7.cc/plugin-support-global":"false","w7.cc/plugin-support-rule":"true"}}}]}
JSON
run --gateway -n higress-system --apply
jq -e '.metadata.labels=={"w7panel.com/group-name":"demo"} and .spec==null and .metadata.annotations=={
 "addon.w7panel.com/plugin-support-global":"false","addon.w7panel.com/plugin-support-rule":"true",
 "w7.cc/plugin-support-global":null,"w7.cc/plugin-support-rule":null,
 "w7.cc/plugin-enabled":null,"w7.cc/plugin-disabled-state":null}' "$TMPDIR/patch-plugin" >/dev/null
jq '.items[0].metadata.labels["w7panel.com/group-name"]="conflict"' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
rm "$TMPDIR/patch"
if run --gateway --apply; then exit 1; fi
test ! -f "$TMPDIR/patch"
cat > "$TMPDIR/list" <<'JSON'
{"items":[
 {"kind":"WasmPlugin","metadata":{"name":"implicit","namespace":"higress-system","resourceVersion":"1"},
  "spec":{"defaultConfigDisable":true,"matchRules":[{"ingress":["tenant/shop"]}]}},
 {"kind":"WasmPlugin","metadata":{"name":"old-off","namespace":"higress-system","resourceVersion":"2",
  "annotations":{"w7.cc/plugin-support-rule":"false"}},"spec":{"matchRules":[{}]}},
 {"kind":"WasmPlugin","metadata":{"name":"explicit-off","namespace":"higress-system","resourceVersion":"3",
  "annotations":{"addon.w7panel.com/plugin-support-rule":"false","w7.cc/plugin-support-rule":"true"}},"spec":{"matchRules":[{}]}},
 {"kind":"WasmPlugin","metadata":{"name":"empty","namespace":"higress-system","resourceVersion":"4"},"spec":{"matchRules":[]}}
]}
JSON
run --gateway -n higress-system --apply
jq -e '.spec==null and .metadata.annotations=={"addon.w7panel.com/plugin-support-rule":"true"}' "$TMPDIR/patch-implicit" >/dev/null
jq -e '.metadata.annotations=={"addon.w7panel.com/plugin-support-rule":"false","w7.cc/plugin-support-rule":null}' "$TMPDIR/patch-old-off" >/dev/null
jq -e '.metadata.annotations=={"w7.cc/plugin-support-rule":null}' "$TMPDIR/patch-explicit-off" >/dev/null
test ! -f "$TMPDIR/patch-empty"
jq --slurpfile patch "$TMPDIR/patch-implicit" '.items = [.items[0] * $patch[0]]' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
rm "$TMPDIR/patch"
run --gateway -n higress-system --apply
test ! -f "$TMPDIR/patch"
# Helm v3 Secret mode: outer Kubernetes base64 and inner Helm base64+gzip.
fixture_release() {
    gzip -c < "$TMPDIR/revision" | base64 | tr -d '\r\n' | base64 | tr -d '\r\n' > "$TMPDIR/data"
    jq -n --rawfile data "$TMPDIR/data" '{items:[{type:"helm.sh/release.v1",
        metadata:{namespace:"tenant",name:"sh.helm.release.v1.demo.v2",resourceVersion:"42",
          labels:{owner:"helm","w7.cc/source":"zpk","w7.cc/identifie":"demo",status:"superseded"}},
        data:{release:$data}}]}' > "$TMPDIR/list"
}
cat > "$TMPDIR/revision" <<'JSON'
{"name":"demo","namespace":"tenant","version":2,"chart":{"metadata":{"name":"demo","annotations":{
 "w7.cc/source":"zpk","w7.cc/title":"Demo","w7.cc/manifest-type":"docker","w7.cc/chart-version":"1",
 "w7.cc/identifie":"demo","w7.cc/zpk-version":"2","w7.cc/logo":"logo","w7.cc/zpk-url":"https://example.org/info",
 "w7.cc/deny-delete":"true","w7.cc/core-app":"true","addon.w7panel.com/app-attribute":"[\"deny-delete\",\"extra\"]","example.org/keep":"yes"}},
 "templates":[{"name":"unchanged"}]},"manifest":"w7.cc/title","config":{"value":"private-fixture","id":9007199254740993}}
JSON
fixture_release
run --helm-releases -n tenant || { tail "$TMPDIR/log"; exit 1; }
test ! -f "$TMPDIR/patch"
run --helm-releases -n tenant --apply
jq -e '.metadata.resourceVersion=="42" and .metadata.labels=={"w7.cc/source":null,"w7.cc/identifie":null,
    "w7panel.com/source":"zpk","w7panel.com/identifie":"demo"}' "$TMPDIR/patch" >/dev/null
jq -rj .data.release "$TMPDIR/patch" | base64 -d | base64 -d | gzip -dc > "$TMPDIR/decoded"
jq -e --slurpfile before "$TMPDIR/revision" '
  (del(.chart.metadata)==($before[0]|del(.chart.metadata))) and
  (.chart.metadata | .appVersion=="2" and .icon=="logo" and .home=="https://example.org/info" and
    .annotations=={"w7panel.com/source":"zpk","w7panel.com/identifie":"demo","w7panel.com/addon-type":"docker",
      "w7panel.com/title":"Demo","w7panel.com/deny-delete":"true","w7panel.com/core-app":"true",
      "addon.w7panel.com/app-attribute":"[\"deny-delete\",\"extra\"]","example.org/keep":"yes"})' "$TMPDIR/decoded" >/dev/null
grep -q '9007199254740993' "$TMPDIR/decoded"
jq --slurpfile patch "$TMPDIR/patch" '.items[0] *= $patch[0] | .items[0].metadata.labels |= with_entries(select(.value!=null))' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
rm "$TMPDIR/patch"
run --helm-releases --apply
test ! -f "$TMPDIR/patch"
# A panel flag, even when false, wins over an older addon key on a release.
jq '.chart.metadata.annotations |= (.["addon.w7panel.com/deny-delete"]="true" |
  .["w7panel.com/deny-delete"]="false" | .["addon.w7panel.com/core-app"]="true" | del(.["w7panel.com/core-app"]))' "$TMPDIR/decoded" > "$TMPDIR/new"
cp "$TMPDIR/revision" "$TMPDIR/before-flags"
mv "$TMPDIR/new" "$TMPDIR/revision"
fixture_release
run --helm-releases --apply
jq -rj .data.release "$TMPDIR/patch" | base64 -d | base64 -d | gzip -dc | jq -e '
    .chart.metadata.annotations | .["w7panel.com/deny-delete"]=="false" and .["w7panel.com/core-app"]=="true" and
    .["addon.w7panel.com/deny-delete"]==null and .["addon.w7panel.com/core-app"]==null' >/dev/null
rm "$TMPDIR/patch"
mv "$TMPDIR/before-flags" "$TMPDIR/revision"
jq '.chart.metadata.home="conflicting"' "$TMPDIR/revision" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/revision"
fixture_release
if run --helm-releases --apply; then exit 1; fi
test ! -f "$TMPDIR/patch"
jq '.items[0].data.release="broken"' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
if run --helm-releases --apply; then exit 1; fi
test ! -f "$TMPDIR/patch"
if grep -q private-fixture "$TMPDIR/log" "$TMPDIR/calls"; then exit 1; fi
# Historical helmgo stored workload labels, while a third-party chart may own its homepage.
cat > "$TMPDIR/revision" <<'JSON'
{"name":"demo","namespace":"tenant","version":2,"chart":{"metadata":{"name":"upstream","home":"https://example.org","annotations":{"example.org/title":"keep"}}}}
JSON
fixture_release
jq '.items[0].metadata.labels={owner:"helm","app.kubernetes.io/created-by":"zpk","w7.cc/identifie":"demo","w7.cc/group-name":"demo","w7.cc/has-shell":"true","other":"keep"}' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
run --helm-releases --apply
jq -e 'keys==["metadata"] and .metadata.labels=={"w7.cc/identifie":null,"w7panel.com/identifie":"demo","w7panel.com/source":"zpk","w7.cc/group-name":null,"w7panel.com/group-name":"demo","w7.cc/has-shell":null}' "$TMPDIR/patch" >/dev/null
rm "$TMPDIR/patch"
jq '.items[0].metadata.labels={owner:"helm","other":"keep"}' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
run --helm-releases --apply
test ! -f "$TMPDIR/patch"
if grep -q private-fixture "$TMPDIR/log" "$TMPDIR/calls"; then exit 1; fi

# A dedicated menu migration must leave legacy data and current values intact.
cat > "$TMPDIR/list" <<'JSON'
{"items":[{"metadata":{"name":"legacy-menu","namespace":"tenant","resourceVersion":"41",
 "labels":{"w7.cc/group-name":"legacy-menu","w7.cc/menu-location":"top","role.w7.cc/founder":"true","w7.cc/order":"3","w7panel.com/order":"7"},
 "annotations":{"w7.cc/manifest-type":"app-plugin","w7.cc/presentation-mode":"singleton"}}},
 {"metadata":{"name":"deleting","namespace":"tenant","deletionTimestamp":"2026-12-15T00:00:00Z","labels":{"w7.cc/group-name":"gone"}}}]}
JSON
run --microapps -n tenant
test ! -f "$TMPDIR/patch-legacy-menu"
run --microapps -n tenant --apply
jq -e '.=={metadata:{resourceVersion:"41",labels:{"w7panel.com/group-name":"legacy-menu"},annotations:{"addon.w7panel.com/manifest-type":"app-plugin","addon.w7panel.com/presentation-mode":"singleton"}}}' "$TMPDIR/patch-legacy-menu" >/dev/null
jq --slurpfile patch "$TMPDIR/patch-legacy-menu" '.items[0] *= $patch[0]' "$TMPDIR/list" > "$TMPDIR/new"
mv "$TMPDIR/new" "$TMPDIR/list"
run --microapps -n tenant --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'

# Old application Jobs may outlive their installer. Only patch the labels
# consumed by the script page, including when the Job is suspended.
jq -n '
  def job($name):
    {metadata:{name:$name,namespace:"default",resourceVersion:"42",
      labels:{app:"web","w7.cc/job-source":"appgroup","w7.cc/group-name":"shop",searchJob:"keep"}},
     spec:{suspend:true,template:{metadata:{labels:{"w7.cc/job-source":"appgroup"}}}}};
  {items:[
    job("manual"),
    (job("source-only") | .metadata.labels["w7panel.com/group-name"]="current"),
    (job("group-only") | .metadata.labels["w7panel.com/job-source"]="appgroup"),
    (job("no-source") | del(.metadata.labels["w7.cc/job-source"]) | .metadata.annotations["w7.cc/job-source"]="appgroup"),
    (job("no-group") | del(.metadata.labels["w7.cc/group-name"])),
    (job("no-app") | del(.metadata.labels.app)),
    (job("other-space") | .metadata.namespace="other"),
    (job("deleted") | .metadata.deletionTimestamp="2026-12-01T00:00:00Z"),
    (job("empty") | .metadata.labels["w7panel.com/group-name"]=""),
    (job("cron-source") | .metadata.labels["w7panel.com/job-source"]="cronjob"),
    (job("cron-child") | .metadata.ownerReferences=[{kind:"CronJob"}]),
    (job("other") | .metadata.labels["w7.cc/job-source"]="custom"),
    (job("pre-install") | .metadata.annotations["helm.sh/hook"]="pre-install"),
    (job("helm") | .metadata.labels["w7.cc/helm-install"]="true"),
    (job("upgrade") | .metadata.labels["w7panel.com/shell-type"]="upgrade"),
    (job("build") | .spec.template.metadata.annotations["w7panel.com/skip-appgroup-scheduling"]="true")
  ]}' > "$TMPDIR/list"
: > "$TMPDIR/calls"
run --job-labels --context local -n default
tail -1 "$TMPDIR/log" | grep -q 'planned 3 errors 0'
grep -qx -- '--context local get jobs.batch -n default --selector=app -o json' "$TMPDIR/calls"
if grep -q 'patch ' "$TMPDIR/calls"; then exit 1; fi
run --job-labels --context local -n default --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 3 errors 0'
grep -q -- '--context local patch jobs.batch manual -n default --type=merge' "$TMPDIR/calls"
jq -e '. == {metadata:{resourceVersion:"42",labels:{"w7panel.com/job-source":"appgroup","w7panel.com/group-name":"shop"}}}' "$TMPDIR/patch-manual" >/dev/null
jq -e '. == {metadata:{resourceVersion:"42",labels:{"w7panel.com/job-source":"appgroup"}}}' "$TMPDIR/patch-source-only" >/dev/null
jq -e '. == {metadata:{resourceVersion:"42",labels:{"w7panel.com/group-name":"shop"}}}' "$TMPDIR/patch-group-only" >/dev/null
for name in manual source-only group-only; do
    jq --arg name "$name" --slurpfile patch "$TMPDIR/patch-$name" '(.items[] | select(.metadata.name==$name)) *= $patch[0]' "$TMPDIR/list" > "$TMPDIR/new"
    mv "$TMPDIR/new" "$TMPDIR/list"
done
run --job-labels -n default --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'

# Only the selected resource annotations may change. Job metadata in a
# CronJob must carry the new keys to future Jobs without editing Pod fields.
fixtures="$TMPDIR/annotations"
mkdir "$fixtures"
cat > "$fixtures/ingresses.networking.k8s.io" <<'JSON'
{"items":[
 {"metadata":{"name":"domain","namespace":"tenant","resourceVersion":"11","annotations":{
   "w7panel.com/tls-route":"passthrough","w7panel.com/tls-restore":"private-fixture",
   "w7.cc/require-https":"false","w7.cc/deny-delete":"true","w7.cc/ssl-redirect":"false",
   "w7.cc/ingress-backends":"{\"web\":{\"name\":\"proxy\",\"port\":{\"number\":8443}}}",
   "w7.cc/custom-hook":"true","w7.cc/dns-profile":"private-fixture","w7.cc/start-params":"[]"}}},
 {"metadata":{"name":"current","namespace":"tenant","annotations":{
   "w7panel.com/tls-route":"passthrough","addon.w7panel.com/tls-route":"termination",
   "w7.cc/deny-delete":"true","addon.w7panel.com/deny-delete":"false",
   "w7.cc/ssl-redirect":"true","addon.w7panel.com/ssl-redirect":""}}},
 {"metadata":{"name":"gone","namespace":"tenant","deletionTimestamp":"2026-12-24T00:00:00Z","annotations":{"w7.cc/deny-delete":"true"}}}
]}
JSON
for kind in deployments statefulsets daemonsets; do
    jq -n --arg name "$kind" '{items:[{metadata:{name:$name,namespace:"tenant",resourceVersion:"12",
        annotations:{"w7.cc/tradition-runtime-config":"private-fixture","w7.cc/start-params":"[ {\"name\":\"private-fixture\"} ]","w7.cc/deny-delete":"true"}},
        spec:{template:{metadata:{annotations:{"w7.cc/lxcfs":"true","w7.cc/start-params":"pod-only"}}}}},
        {metadata:{name:"params-only",namespace:"tenant",resourceVersion:"15",annotations:{"w7.cc/start-params":"[]"}}},
        {metadata:{name:"empty",annotations:{"w7.cc/start-params":"[]","addon.w7panel.com/start-params":""}}},
        {metadata:{name:"current",annotations:{"w7.cc/start-params":"old","addon.w7panel.com/start-params":"[]"}}},
        {metadata:{name:"deleting",deletionTimestamp:"2026-12-24T00:00:00Z",annotations:{"w7.cc/start-params":"[]"}}}]}' > "$fixtures/$kind.apps"
done
cat > "$fixtures/jobs.batch" <<'JSON'
{"items":[{"metadata":{"name":"script","namespace":"tenant","resourceVersion":"13",
 "labels":{"w7.cc/job-source":"skip"},"annotations":{"w7.cc/title":"run","w7.cc/custom-hook":"true","w7.cc/start-params":"[]",
 "w7.cc/job-source":"appgroup","w7.cc/job-source-name":"site","w7.cc/job-source-title":"001"}}},
 {"metadata":{"name":"pod-only","namespace":"tenant"},"spec":{"template":{"metadata":{"annotations":{"w7.cc/job-source":"skip"}}}}}]}
JSON
cat > "$fixtures/cronjobs.batch" <<'JSON'
{"items":[{"metadata":{"name":"daily","namespace":"tenant","resourceVersion":"14","annotations":{"w7.cc/start-params":"[]"}},
 "spec":{"jobTemplate":{"metadata":{"annotations":{"w7.cc/job-source":"cronjob","w7.cc/job-source-name":"daily",
 "w7.cc/job-source-title":"old","w7panel.com/job-source-title":"new","w7.cc/start-params":"[{\"name\":\"JOB\"}]"}},
 "spec":{"template":{"metadata":{"annotations":{"w7.cc/deny-delete":"skip"}}}}}}}]}
JSON
# Ignore legacy startup parameters even when other annotations need migration.
: > "$TMPDIR/calls"
run --annotations --context local -n tenant
tail -1 "$TMPDIR/log" | grep -q 'planned 6 errors 0'
if grep -q 'patch ' "$TMPDIR/calls"; then exit 1; fi
run --annotations --context local -n tenant --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 6 errors 0'
test ! -f "$TMPDIR/patch-params-only"
grep -q -- '--context local patch deployments.apps deployments -n tenant --type=merge' "$TMPDIR/calls"
grep -q -- '--context local patch ingresses.networking.k8s.io domain -n tenant --type=merge' "$TMPDIR/calls"
jq -e '. == {metadata:{resourceVersion:"11",annotations:{"addon.w7panel.com/tls-route":"passthrough",
    "addon.w7panel.com/deny-delete":"true","addon.w7panel.com/require-https":"false","addon.w7panel.com/ssl-redirect":"false",
    "addon.w7panel.com/ingress-backends":"{\"web\":{\"name\":\"proxy\",\"port\":{\"number\":8443}}}"}}}' "$TMPDIR/patch-domain" >/dev/null
for kind in deployments statefulsets daemonsets; do
    jq -e '. == {metadata:{resourceVersion:"12",annotations:{"addon.w7panel.com/tradition-runtime-config":"private-fixture"}}}' "$TMPDIR/patch-$kind" >/dev/null
done
jq -e '. == {metadata:{resourceVersion:"13",annotations:{"addon.w7panel.com/custom-hook":"true","w7panel.com/title":"run",
    "w7panel.com/job-source":"appgroup","w7panel.com/job-source-name":"site","w7panel.com/job-source-title":"001"}}}' "$TMPDIR/patch-script" >/dev/null
jq -e '. == {metadata:{resourceVersion:"14"},spec:{jobTemplate:{metadata:{annotations:{
    "w7panel.com/job-source":"cronjob","w7panel.com/job-source-name":"daily"}}}}}' "$TMPDIR/patch-daily" >/dev/null
if grep -q private-fixture "$TMPDIR/log" "$TMPDIR/calls"; then exit 1; fi
for file in "$fixtures"/*; do
    name=$(jq -r '.items[0].metadata.name' "$file")
    jq --slurpfile patch "$TMPDIR/patch-$name" '.items[0] *= $patch[0]' "$file" > "$TMPDIR/new"
    mv "$TMPDIR/new" "$file"
done
run --annotations --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'
# Migrate just the workload switch. Keep explicit panel values, Ingress and Pod metadata.
jq '.items[0].metadata.annotations += {"addon.w7panel.com/deny-delete":"false"}' "$fixtures/deployments.apps" > "$TMPDIR/new"
mv "$TMPDIR/new" "$fixtures/deployments.apps"
jq '.items[0].metadata.annotations += {"addon.w7panel.com/deny-delete":"true","w7panel.com/deny-delete":""}' "$fixtures/jobs.batch" > "$TMPDIR/new"
mv "$TMPDIR/new" "$fixtures/jobs.batch"
jq '.items[0].spec.jobTemplate.metadata.annotations["addon.w7panel.com/deny-delete"]="true"' "$fixtures/cronjobs.batch" > "$TMPDIR/new"
mv "$TMPDIR/new" "$fixtures/cronjobs.batch"
: > "$TMPDIR/calls"
run --workload-flags
tail -1 "$TMPDIR/log" | grep -q 'planned 5 errors 0'
if grep -q 'patch ' "$TMPDIR/calls"; then exit 1; fi
run --workload-flags --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 5 errors 0'
if grep -q ingresses "$TMPDIR/calls"; then exit 1; fi
jq -e '. == {metadata:{resourceVersion:"12",annotations:{"w7.cc/deny-delete":null,
    "addon.w7panel.com/deny-delete":null,"w7panel.com/deny-delete":"false"}}}' "$TMPDIR/patch-deployments" >/dev/null
for kind in statefulsets daemonsets; do
    jq -e '. == {metadata:{resourceVersion:"12",annotations:{"w7.cc/deny-delete":null,
        "w7panel.com/deny-delete":"true"}}}' "$TMPDIR/patch-$kind" >/dev/null
done
jq -e '. == {metadata:{resourceVersion:"13",annotations:{"addon.w7panel.com/deny-delete":null}}}' "$TMPDIR/patch-script" >/dev/null
jq -e '. == {metadata:{resourceVersion:"14"},spec:{jobTemplate:{metadata:{annotations:{
    "addon.w7panel.com/deny-delete":null,"w7panel.com/deny-delete":"true"}}}}}' "$TMPDIR/patch-daily" >/dev/null
for file in "$fixtures"/*.apps "$fixtures"/*.batch; do
    name=$(jq -r '.items[0].metadata.name' "$file")
    jq --slurpfile patch "$TMPDIR/patch-$name" '.items[0] *= $patch[0] |
        walk(if type=="object" then with_entries(select(.value!=null)) else . end)' "$file" > "$TMPDIR/new"
    mv "$TMPDIR/new" "$file"
done
run --workload-flags --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'
# Only remove the panel script list, including empty values. The old key,
# current domain bindings and Pod templates must not appear in the patch.
cat > "$fixtures/appgroups.w7panel.com" <<'JSON'
{"items":[
 {"metadata":{"name":"tenant.shop","labels":{"w7panel.com/namespace":"tenant"},"resourceVersion":"21",
   "annotations":{"w7panel.com/shells":"private-fixture","w7.cc/shells":"legacy","w7panel.com/domains":"[]"}}},
 {"metadata":{"name":"other.shop","labels":{"w7panel.com/namespace":"other"},"annotations":{"w7panel.com/shells":"[]"}}},
 {"metadata":{"name":"legacy","namespace":"tenant","annotations":{"w7.cc/shells":"legacy"}}},
 {"metadata":{"name":"deleting","namespace":"tenant","deletionTimestamp":"2026-01-01T00:00:00Z","annotations":{"w7panel.com/shells":"[]"}}}
]}
JSON
for resource in deployments.apps microapps.w7panel.com; do
    jq -n --arg name "$resource" '{items:[{metadata:{name:$name,namespace:"tenant",resourceVersion:"21",
        labels:{"app.kubernetes.io/created-by":"zpk","app.kubernetes.io/managed-by-sub":"w7panel"},
        annotations:{"w7panel.com/shells":""}},spec:{template:{metadata:{annotations:{"w7panel.com/shells":"keep"}}}}}]}' > "$fixtures/$resource"
done
: > "$TMPDIR/calls"
run --remove-shells -n tenant
tail -1 "$TMPDIR/log" | grep -q 'planned 3 errors 0'
if grep -q 'patch ' "$TMPDIR/calls"; then exit 1; fi
for resource in deployments.apps microapps.w7panel.com; do
    grep -Fq "get $resource -n tenant --selector=app.kubernetes.io/created-by=zpk,app.kubernetes.io/managed-by-sub=w7panel" "$TMPDIR/calls"
done
touch "$TMPDIR/conflict"
if run --remove-shells -n tenant --apply; then exit 1; fi
rm "$TMPDIR/conflict"
run --remove-shells -n tenant --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 3 errors 0'
if grep -q private-fixture "$TMPDIR/log" "$TMPDIR/calls"; then exit 1; fi
grep -q 'patch appgroups.w7panel.com tenant.shop --type=merge' "$TMPDIR/calls"
grep -q 'patch deployments.apps deployments.apps -n tenant --type=merge' "$TMPDIR/calls"
for resource in appgroups.w7panel.com deployments.apps microapps.w7panel.com; do
    name=$(jq -r '.items[0].metadata.name' "$fixtures/$resource")
    jq -e '. == {metadata:{resourceVersion:"21",annotations:{"w7panel.com/shells":null}}}' "$TMPDIR/patch-$name" >/dev/null
    jq 'del(.items[0].metadata.annotations["w7panel.com/shells"])' "$fixtures/$resource" > "$TMPDIR/new"
    mv "$TMPDIR/new" "$fixtures/$resource"
done
run --remove-shells -n tenant --apply
tail -1 "$TMPDIR/log" | grep -q 'changed 0 errors 0'
echo "AppGroup, MicroApp, gateway, application annotation and Helm release migration checks passed"
