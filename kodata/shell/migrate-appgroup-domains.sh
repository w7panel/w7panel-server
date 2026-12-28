#!/bin/sh
# One-time upgrade after the final AppGroup schema is served. Preview by default.
set +x
set -eu
umask 077
apply=false
case "$#:${1:-}" in
    0:) ;;
    1:--apply) apply=true ;;
    *) echo "Usage: $0 [--apply]" >&2; exit 2 ;;
esac
k() { "${KUBECTL:-kubectl}" "$@"; }
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

k get crd appgroups.w7panel.com -o json > "$tmp/crd"
jq -e '.spec.scope=="Cluster" and any(.spec.versions[]?; .name=="v1alpha1" and .served and
    (.schema.openAPIV3Schema.properties.status.properties.network.properties |
     .domains.items.type=="string" and .defaultDomain.type=="string"))' "$tmp/crd" >/dev/null ||
    { echo "AppGroup domain schema is not ready" >&2; exit 1; }

k get appgroups.w7panel.com -o json > "$tmp/groups"
# A few older helm-sync groups kept the default only on the Deployment.
echo '{"items":[]}' > "$tmp/deployments"
if jq -e 'any(.items[]; .metadata.annotations["w7panel.com/helm-sync"]=="true" and .status.network.defaultDomain==null)' "$tmp/groups" >/dev/null; then
    k get deployments.apps -A -o json > "$tmp/deployments"
fi

# Only fill missing network status fields, leaving labels and annotations untouched.
jq -c --slurpfile deployments "$tmp/deployments" '
def active: .items[] | select(.metadata.deletionTimestamp==null);
def old($key): .annotations["w7panel.com/"+$key] // .annotations["w7.cc/"+$key];
def domains:
    (try fromjson catch []) |
    if type=="array" then map(strings | select(test("^https?://[^/\\s][^\\s]*$";"i"))) else [] end;
(reduce ($deployments[0] | active | .metadata | select((old("default-domain") // "")!="")) as $d ({};
    ($d.labels["w7panel.com/group-name"] // $d.labels.group // "") as $group |
    .[$d.namespace][$group] += [$d|old("default-domain")])) as $defaults |
active | .metadata as $m | .status as $s |
($m|old("domains")) as $raw |
($m|old("default-domain") // (if .annotations["w7panel.com/helm-sync"]=="true" then
    $defaults[.labels["w7panel.com/namespace"] // "default"][.name] // [] | unique | select(length==1) | .[0]
 else null end) // "") as $preferred |
select($raw!=null or $preferred!="") |
{} |
if $s.network.domains==null then .network.domains=($raw|domains) else . end |
if $s.network.defaultDomain==null and $preferred!="" then .network.defaultDomain=$preferred else . end |
select(.network!=null) |
if $s.install.phase==null then .install.phase="" else . end |
if $s.runtime==null then .runtime={items:[],ready:false,isZeroReplicas:false} else . end |
if ($m.resourceVersion // "")=="" then error("missing resourceVersion") else
    {name:$m.name,patch:{metadata:{resourceVersion:$m.resourceVersion},status:.}} end
' "$tmp/groups" > "$tmp/plan"

while IFS= read -r row; do
    printf '%s\n' "$row" > "$tmp/row"
    name=$(jq -er .name "$tmp/row")
    echo "appgroups.w7panel.com $name"
    if "$apply"; then
        jq -e .patch "$tmp/row" > "$tmp/patch"
        k patch appgroups.w7panel.com "$name" --type=merge --patch-file "$tmp/patch" -o json > "$tmp/result" 2>/dev/null ||
            { echo "Failed to migrate AppGroup $name, retry the upgrade" >&2; exit 1; }
        jq -e --slurpfile patch "$tmp/patch" '
            .status.network as $s | $patch[0].status.network | all(to_entries[]; $s[.key]==.value)
        ' "$tmp/result" >/dev/null || { echo "Verification failed for AppGroup $name" >&2; exit 1; }
    fi
done < "$tmp/plan"
