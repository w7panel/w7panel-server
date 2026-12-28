#!/bin/sh
# Exercise the real planner with an offline, resourceVersion-aware kubectl.
set -eu
dir=$(dirname "$0")
script="$dir/migrate-appgroup-domains.sh"
export state
state=$(mktemp -d)
trap 'rm -rf "$state"' EXIT
kubectl patch --local -f "$dir/../crds/w7panel.com_appgroups.yaml" --type=merge -p '{}' -o json > "$state/schema"
export KUBECTL="$state/kubectl"
cat > "$KUBECTL" <<'MOCK'
#!/bin/sh
set -eu
echo "$*" >> "$state/calls"
if [ "$1" = get ]; then
    if [ "$2" = crd ]; then cat "$state/schema"; exit; fi
    cat "$state/$2"
    exit
fi
[ "$1" = patch ]
[ "$2" = appgroups.w7panel.com ]
name=$3
shift 3
[ "$1 $2 $4 $5" = "--type=merge --patch-file -o json" ]
if [ "$name" = "${FAIL:-}" ]; then echo private-fixture >&2; exit 1; fi
file="$state/appgroups.w7panel.com"
jq -e '(.metadata|keys)==["resourceVersion"] and (keys==["metadata","status"])' "$3" >/dev/null
jq -e --slurpfile patch "$3" --arg name "$name" '
    def target: .metadata.name==$name;
    $patch[0] as $p | if ([.items[]|select(target)] | length)!=1 then error("wrong target") else . end |
    (.items[] | select(target)) |= (
      if .metadata.resourceVersion!=$p.metadata.resourceVersion then error("stale version") else . end |
      . * $p | walk(if type=="object" then with_entries(select(.value!=null)) else . end) |
      .metadata.resourceVersion=((.metadata.resourceVersion|tonumber)+1|tostring))
' "$file" > "$state/next"
mv "$state/next" "$file"
jq -e --arg name "$name" '.items[]|select(.metadata.name==$name)' "$file"
MOCK
chmod +x "$KUBECTL"
groups="$state/appgroups.w7panel.com"
cat > "$groups" <<'JSON'
{"items":[
 {"metadata":{"name":"team.shop","resourceVersion":"1","labels":{"w7panel.com/namespace":"team","w7panel.com/parent":"team.parent","w7panel.com/default-domain":"true","w7.cc/keep":"old"},
  "annotations":{"w7panel.com/domains":"[\"https://one.test/path\",\"http://two.test\",null,\"invalid\"]","w7panel.com/default-domain":"http://private-fixture.test",
  "w7.cc/default-domain":"http://stale.test","w7panel.com/ingress-config":"keep","w7panel.com/ingress-domains":"keep"}},
  "spec":{"network":{"domainTemplate":"*.test"}},
  "status":{"install":{"phase":"deployed"},"runtime":{"items":[],"ready":true,"isZeroReplicas":false}}},
 {"metadata":{"name":"team.parent","resourceVersion":"2","labels":{"w7panel.com/namespace":"team"}}},
 {"metadata":{"name":"team.unbound","resourceVersion":"3","labels":{"w7panel.com/namespace":"team"},
  "annotations":{"w7panel.com/default-domain":"https://missing.test","w7panel.com/domains":"not-json"}}},
 {"metadata":{"name":"old","resourceVersion":"4","labels":{"w7panel.com/namespace":"default"},
  "annotations":{"w7.cc/default-domain":"http://old.test","w7.cc/domains":"[\"http://old.test\"]"}}},
 {"metadata":{"name":"current","resourceVersion":"5","labels":{"w7panel.com/namespace":"default"},
  "annotations":{"w7panel.com/default-domain":"http://obsolete.test"}},"status":{"network":{"domains":["https://live.test"],"defaultDomain":"https://live.test"}}},
 {"metadata":{"name":"partial","resourceVersion":"6","annotations":{"w7panel.com/domains":"[\"http://obsolete.test\"]","w7panel.com/default-domain":"http://preferred.test"}},"status":{"network":{"domains":[]}}},
 {"metadata":{"name":"sync","resourceVersion":"8","labels":{"w7panel.com/namespace":"default"},"annotations":{"w7panel.com/helm-sync":"true"}}}
]}
JSON
echo '{"items":[{"metadata":{"name":"external","namespace":"default","labels":{"group":"sync"},
    "annotations":{"w7panel.com/default-domain":"https://sync.test"}}}]}' > "$state/deployments.apps"
jq '[.items[].metadata|del(.resourceVersion)]' "$groups" > "$state/before"
sh "$script" > "$state/log"
grep -q 'appgroups.w7panel.com team.shop' "$state/log"
if grep -Eq 'patch |private-fixture' "$state/calls" "$state/log"; then exit 1; fi
if FAIL=team.shop sh "$script" --apply >> "$state/log" 2>&1; then exit 1; fi
jq -e '.items[0].metadata.annotations["w7panel.com/default-domain"]!=null' "$groups" >/dev/null
sh "$script" --apply >> "$state/log"
jq -e '
   (.items | INDEX(.metadata.name)) as $g |
   $g["team.shop"] as $s |
   $s.status.network=={domains:["https://one.test/path","http://two.test"],defaultDomain:"http://private-fixture.test"} and
   $s.spec.network=={domainTemplate:"*.test"} and
   $s.status.runtime.ready and $s.status.install.phase=="deployed" and
   $g.partial.status.network=={domains:[],defaultDomain:"http://preferred.test"} and
   $g["team.parent"].status.network==null and
   $g["team.unbound"].status.network=={domains:[],defaultDomain:"https://missing.test"} and
   $g["team.unbound"].status.install.phase=="" and $g["team.unbound"].status.runtime.items==[] and
   $g.old.status.network=={domains:["http://old.test"],defaultDomain:"http://old.test"} and
   $g.current.status.network=={domains:["https://live.test"],defaultDomain:"https://live.test"} and
   $g.sync.status.network=={domains:[],defaultDomain:"https://sync.test"}
' "$groups" >/dev/null
jq '[.items[].metadata|del(.resourceVersion)]' "$groups" > "$state/after"
diff -u "$state/before" "$state/after"
if grep -q private-fixture "$state/calls" "$state/log"; then exit 1; fi
sh "$script" --apply > "$state/retry"
[ ! -s "$state/retry" ]
echo "AppGroup domain migration passed"
