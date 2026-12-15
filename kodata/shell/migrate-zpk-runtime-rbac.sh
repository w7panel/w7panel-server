#!/bin/sh
# TODO：下个大版本删除此一次性迁移脚本及对应测试，并移除 migrate-legacy-crds.sh 中的调用和完成标记逻辑。
# Only the upgrade entry point records completion. Direct invocation defaults to preview.
set -eu
umask 077
case "${1:---dry-run}" in
  --dry-run) apply=false ;;
  --apply) apply=true ;;
  *) echo "Usage: $0 [--dry-run | --apply]" >&2; exit 2 ;;
esac
[ "$#" -le 1 ] || exit 2
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
kube() { "${KUBECTL:-kubectl}" --request-timeout=30s "$@"; }
fail() { echo "ZPK RBAC $ns/$release: $*" >&2; exit 1; }

# Select Helm-owned release bindings only. The panel also uses a founder
# annotation, so verify the original ZPK templates before writing anything.
kube get clusterrolebindings -l app.kubernetes.io/managed-by=Helm -o json > "$tmp/list"
jq -c '
  .items[] | .metadata as $m |
  select(($m.labels["w7panel.com/identifie"] // $m.labels["w7.cc/identifie"] // "") != "" and
    $m.annotations["meta.helm.sh/release-name"] == $m.name and
    .roleRef.kind == "ClusterRole" and .roleRef.name == $m.name and
    (.subjects | length) == 1 and .subjects[0].kind == "ServiceAccount")
' "$tmp/list" > "$tmp/candidates"

# Helm supplies a Go text/template. Only request these four template sources,
# never release values, token contents or the full rendered manifest.
templates='{{printf "chart:%s\n" .Release.Name}}{{range .Release.Chart.Templates}}{{if or (eq .Name "templates/serviceaccount.yaml") (eq .Name "templates/clusterrole.yaml") (eq .Name "templates/clusterrolebinding.yaml") (eq .Name "templates/secret.yaml")}}{{printf "@@%s\n%s\n" .Name .Data}}{{end}}{{end}}'

# Check both objects before creating either. A retry accepts only our exact
# role and binding, never adopting a foreign or more permissive role.
check_object() {
  kube get "$1" "$release" -n "$ns" --ignore-not-found -o json > "$tmp/$1.live"
  [ -s "$tmp/$1.live" ] || return 0
  jq -e --slurpfile expected "$tmp/$1" '
    $expected[0] as $want |
    (.metadata.annotations | contains($want.metadata.annotations)) and
    .metadata.labels["app.kubernetes.io/managed-by"] == "Helm" and
    .rules == $want.rules and .roleRef == $want.roleRef and .subjects == $want.subjects
  ' "$tmp/$1.live" >/dev/null || fail "同名 $1 归属或权限冲突"
}

while IFS= read -r row; do
  printf '%s\n' "$row" > "$tmp/binding"
  release=$(jq -er '.metadata.name' "$tmp/binding")
  ns=$(jq -er '.metadata.annotations["meta.helm.sh/release-namespace"] | select(length>0)' "$tmp/binding")
  echo "检查 ZPK RBAC $ns/$release"
  "${HELM:-helm}" get all "$release" -n "$ns" --template "$templates" > "$tmp/chart"
  jq -eRs --arg name "$release" 'startswith("chart:" + $name + "\n")' "$tmp/chart" >/dev/null || fail "无法核对 Helm 发布记录"
  kind=$(jq -erRs '
    split("@@templates/")[1:] | map(split("\n") | {(.[0]):(.[1:]|join("\n"))}) | add // {} |
    if ((.["serviceaccount.yaml"] // "") | contains("w7.cc/menu-name: k3k.permission.founder") and contains("common.serviceAccountName")) then
      if ((.["clusterrole.yaml"] // "") | contains("kind: ClusterRole") and contains("common.labels") and contains("resources: [\"*\"]") and contains("verbs: [\"*\"]")) and
         ((.["clusterrolebinding.yaml"] // "") | contains("kind: ClusterRoleBinding") and contains("kind: ServiceAccount") and contains("roleRef:") and contains("common.labels")) and
         ((.["secret.yaml"] // "") | contains("kubernetes.io/service-account-token") and contains("kubernetes.io/service-account.name:"))
      then "legacy" else error("incomplete ZPK templates") end
    else "other" end
  ' "$tmp/chart")
  [ "$kind" = legacy ] || continue

  # Early charts bound default/<release> even when the actual account differed.
  kube get serviceaccounts -n "$ns" -l app.kubernetes.io/managed-by=Helm -o json > "$tmp/accounts"
  jq -e --arg ns "$ns" --arg name "$release" '
    [.items[].metadata | select(.annotations["meta.helm.sh/release-name"] == $name and
      .annotations["meta.helm.sh/release-namespace"] == $ns and .namespace == $ns and
      (.annotations["w7.cc/menu-name"] == "k3k.permission.founder" or .labels["w7panel.com/restrict-resources"] == "true"))] |
    if length == 1 and .[0].name != "default" and .[0].uid and .[0].resourceVersion
    then .[0] else error("ambiguous or missing runtime account") end
  ' "$tmp/accounts" > "$tmp/sa"
  account=$(jq -er .name "$tmp/sa")
  jq -e --arg ns "$ns" --arg account "$account" '
    .metadata.uid and .metadata.resourceVersion and
    ((.subjects[0].namespace == $ns and .subjects[0].name == $account) or
     (.subjects[0].namespace == "default" and .subjects[0].name == .metadata.name))
  ' "$tmp/binding" >/dev/null || fail "绑定与运行账号不匹配"

  jq --slurpfile sa "$tmp/sa" --arg ns "$ns" '
    {apiVersion:"rbac.authorization.k8s.io/v1", metadata:{
      name:.metadata.name, namespace:$ns, labels:.metadata.labels,
      annotations:{"meta.helm.sh/release-name":.metadata.name,"meta.helm.sh/release-namespace":$ns},
      ownerReferences:[{apiVersion:"v1",kind:"ServiceAccount",name:$sa[0].name,uid:$sa[0].uid}]}}
  ' "$tmp/binding" > "$tmp/base"
  jq '. + {kind:"Role", rules:[
    {apiGroups:["apps"],resources:["deployments","statefulsets","daemonsets","replicasets"],verbs:["get","list","watch","update","patch"]},
    {apiGroups:[""],resources:["pods"],verbs:["get","list","watch","update","patch"]},
    {apiGroups:[""],resources:["pods/log","services","events","configmaps","persistentvolumeclaims"],verbs:["get","list","watch"]}
  ]}' "$tmp/base" > "$tmp/role"
  jq --arg account "$account" '. + {kind:"RoleBinding",
    roleRef:{apiGroup:"rbac.authorization.k8s.io",kind:"Role",name:.metadata.name},
    subjects:[{kind:"ServiceAccount",name:$account,namespace:.metadata.namespace}]}' "$tmp/base" > "$tmp/rolebinding"
  check_object role
  check_object rolebinding
  echo "ZPK RBAC $ns/$release -> ServiceAccount $ns/$account (apply=$apply)"
  [ "$apply" = true ] || continue
  for resource in role rolebinding; do
    if [ ! -s "$tmp/$resource.live" ]; then
      kube create -n "$ns" -f "$tmp/$resource"
    fi
  done
  jq '{metadata:{resourceVersion:.resourceVersion,labels:{"w7panel.com/restrict-resources":"true"},
      annotations:{"w7.cc/menu-name":null}}}' "$tmp/sa" > "$tmp/patch"
  kube patch serviceaccount "$account" -n "$ns" --type=merge --patch-file "$tmp/patch"
  # Do not remove a concurrent replacement. The old ClusterRole stays Helm-owned.
  jq '{apiVersion:"v1",kind:"DeleteOptions",preconditions:(.metadata|{uid,resourceVersion})}' "$tmp/binding" > "$tmp/delete"
  kube delete --raw "/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/$release" -f "$tmp/delete" >/dev/null
done < "$tmp/candidates"
