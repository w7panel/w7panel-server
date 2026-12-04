#!/bin/sh
set -ex

echo "认领既有 Higress HelmChart"
set +x
higress_chart=$(kubectl -n kube-system get helmchart higress --ignore-not-found -o json)
if [ -n "$higress_chart" ]; then
  if ! printf '%s' "$higress_chart" | jq -e '
    (.spec.chart | startswith("https://cdn.w7.cc/w7panel/charts/higress/higress-") and endswith(".tgz")) and
    .spec.targetNamespace == "higress-system" and
    ((.metadata.labels["app.kubernetes.io/managed-by"] // "Helm") == "Helm") and
    ((.metadata.annotations["meta.helm.sh/release-name"] // "w7panel-higress") == "w7panel-higress") and
    ((.metadata.annotations["meta.helm.sh/release-namespace"] // "default") == "default")
  ' >/dev/null; then
    echo "现有 Higress HelmChart 与 w7panel-higress 不匹配，停止自动认领" >&2
    # exit 1
  fi
  kubectl -n kube-system label helmchart higress app.kubernetes.io/managed-by=Helm --overwrite
  kubectl -n kube-system annotate helmchart higress \
    meta.helm.sh/release-name=w7panel-higress \
    meta.helm.sh/release-namespace=default --overwrite
fi

echo "认领既有 cert-manager HelmChart"
certmanager_chart=$(kubectl -n kube-system get helmchart cert-manager --ignore-not-found -o json)
if [ -n "$certmanager_chart" ]; then
  if ! printf '%s' "$certmanager_chart" | jq -e '
    (.spec.chart | startswith("https://cdn.w7.cc/w7panel/charts/cert-manager-") and endswith(".tgz")) and
    .spec.targetNamespace == "cert-manager" and
    ((.metadata.labels["app.kubernetes.io/managed-by"] // "Helm") == "Helm") and
    ((.metadata.annotations["meta.helm.sh/release-name"] // "w7panel-certmanager") == "w7panel-certmanager") and
    ((.metadata.annotations["meta.helm.sh/release-namespace"] // "default") == "default")
  ' >/dev/null; then
    echo "现有 cert-manager HelmChart 与 w7panel-certmanager 不匹配，停止自动认领" >&2
    # exit 1
  fi
  kubectl -n kube-system label helmchart cert-manager app.kubernetes.io/managed-by=Helm --overwrite
  kubectl -n kube-system annotate helmchart cert-manager \
    meta.helm.sh/release-name=w7panel-certmanager \
    meta.helm.sh/release-namespace=default --overwrite
fi
set -x

echo "导入crd"
# Higress CRD 由其 Chart 管理；只强制更新面板自有 CRD，避免覆盖其他 release 的字段。
sh "$KO_DATA_PATH/shell/migrate-jobgroup-queueing.sh"
for crd in "$KO_DATA_PATH"/crds/w7panel.com_*.yaml "$KO_DATA_PATH"/crds/addon.w7panel.com_*.yaml "$KO_DATA_PATH"/crds/microapp.w7.cc_*.yaml; do
  [ -f "$crd" ] || continue
  kubectl apply -f "$crd" --server-side --force-conflicts
done
if kubectl get jobgroups.w7panel.com image-build -n default >/dev/null 2>&1; then
  kubectl patch jobgroups.w7panel.com image-build -n default --subresource=status --type=merge -p '{"status":{"resources":null}}'
fi
kubectl apply -f "$KO_DATA_PATH/yaml/jobgroup/image-build.yaml" --server-side --force-conflicts
sh "$KO_DATA_PATH/shell/migrate-legacy-crds.sh"

echo "导入webhook公共CA"
if kubectl get namespace cert-manager >/dev/null 2>&1 && kubectl get crd certificates.cert-manager.io >/dev/null 2>&1 && kubectl get crd clusterissuers.cert-manager.io >/dev/null 2>&1; then
  kubectl apply -f $KO_DATA_PATH/yaml/webhook-ca.yaml
  kubectl apply -f $KO_DATA_PATH/yaml/w7panel-root-ca.yaml
  helm upgrade cert-manager-csi-driver $KO_DATA_PATH/charts/cert-manager-csi-driver-v0.16.0.tgz \
    --namespace cert-manager \
    --install
  helm upgrade cert-manager-lego-webhook $KO_DATA_PATH/charts/cert-manager-lego-webhook-1.6.2.tgz \
    --namespace cert-manager --install \
    --set certManager.namespace=cert-manager \
    --set certManager.serviceAccountName=cert-manager
else
  echo "cert-manager未就绪，跳过webhook公共CA和CSI Driver"
fi

echo "升级私有DNS"
w7panel privatedns-upgrade

echo "升级用户"
w7panel user-upgrade

echo "升级用户配置"
w7panel w7config-upgrade

# echo "升级站点设置"
if kubectl get crd filingconfigs.w7panel.w7.com >/dev/null 2>&1 \
  || kubectl get crd contactconfigs.w7panel.w7.com >/dev/null 2>&1; then
  w7panel site-setting-upgrade
fi

echo "补齐 Ingress 应用分组"
# w7panel ingress-add-group 

echo "导入yaml"
kubectl apply -f $KO_DATA_PATH/yaml/nvidia.yaml

echo "创建默认登录配置"
kubectl get settings.w7panel.com loginconfigs >/dev/null 2>&1 || kubectl create -f $KO_DATA_PATH/yaml/loginconfig/default.yaml

# echo "卸载默认的vm-operator"
# helm list -n w7-system --filter 'vm-operator' | grep -q 'vm-operator' && helm uninstall vm-operator -n w7-system


echo "卸载旧版metrics pod " # 之前helm cleanup.enabled=false 导致无法删除，手动删除
kubectl delete deployment.apps/vmsingle-vm-operator-k8s-offline-metrics-single -n w7-system --ignore-not-found
kubectl delete deployment.apps/vmagent-vm-operator-k8s-offline-metrics-agent -n w7-system --ignore-not-found

echo "apply longhorn-volumes configmap"
kubectl create -f $KO_DATA_PATH/yaml/longhorn-volumes-config.yaml || echo "已存在longhorn-volumes-config"

echo "创建默认pvc"
# kubectl get pvc default-volume  >/dev/null 2>&1 || kubectl apply -f $KO_DATA_PATH/yaml/default-volume.yaml && kubectl apply -f $KO_DATA_PATH/yaml/default-sc.yaml

# if kubectl get crd settings.longhorn.io &> /dev/null; then
#     echo "CRD settings.longhorn.io 已存在"
#     kubectl create -f $KO_DATA_PATH/yaml/default-sc.yaml || echo "已存在default-sc"
#     kubectl create -f $KO_DATA_PATH/yaml/default-volume-longhorn.yaml || echo "已存在default-volume"
# else
#     echo "CRD settings.longhorn.io 不存在"
#     kubectl create -f $KO_DATA_PATH/yaml/default-volume.yaml || echo "已存在default-volume"
# fi
# install.sh 已使用最新版面板 不需要判断longhorn是否存在
kubectl create -f $KO_DATA_PATH/yaml/default-volume.yaml || echo "已存在default-volume"

# echo "API示例代码"
# kubectl apply -f $KO_DATA_PATH/yaml/code

echo "create权限 不使用apply" 
# kubectl get permission founder >/dev/null 2>&1 || kubectl apply -f $KO_DATA_PATH/yaml/permission/founder.yaml --server-side
kubectl annotate serviceaccount "${SERVICE_ACCOUNT_NAME:-w7panel-offline}" -n "${NAMESPACE:-default}" w7.cc/menu-name- --overwrite || true
kubectl delete permission tech --ignore-not-found
kubectl delete configmap tech -n "${NAMESPACE:-default}" --ignore-not-found
kubectl delete configmap k3k.permission.tech -n "${NAMESPACE:-default}" --ignore-not-found
kubectl delete configmap permission.tech -n "${NAMESPACE:-default}" --ignore-not-found

# 更新内置规则时保留在线修改的域名白名单
sh "$KO_DATA_PATH/shell/apply-builtin-permissions.sh"

echo "迁移 cluster 用户为 normal"
set +x
users=$(kubectl get users -o json)
printf '%s\n' "$users" \
  | jq -r '.items[] | select(.spec.userMode == "cluster" or .spec.role == "cluster") | .metadata.name' \
  | xargs -r -I {} kubectl patch user {} --type=merge -p '{"spec":{"userMode":"normal","role":"normal","permissionName":"normal"}}'
printf '%s\n' "$users" \
  | jq -r '.items[] | select(.spec.userMode != "cluster" and .spec.role != "cluster" and .spec.permissionName == "k3k.permission.normal") | .metadata.name' \
  | xargs -r -I {} kubectl patch user {} --type=merge -p '{"spec":{"permissionName":"normal"}}'
set -x

# echo "升级站点管理"
# w7panel sitemanager-upgrade --version=1.0.24 --identifie=w7_php --is-agent=false
# w7panel sitemanager-upgrade --version=1.0.24 --identifie=w7_go --is-agent=false
# w7panel sitemanager-upgrade --version=1.0.24 --identifie=w7_nodejs --is-agent=false
# w7panel sitemanager-upgrade --version=1.0.24 --identifie=w7_python --is-agent=false
# w7panel sitemanager-upgrade --version=1.0.25 --identifie=w7_sitemanager --is-agent=false
echo "longhorn config" 
# longhorn 可能未安装 导致apply 失败 || 不要报错
kubectl apply -f $KO_DATA_PATH/yaml/longhorn/node-down-pod-deletion-policy.yaml || echo "longhorn set node-down-pod-deletion-policy"
kubectl apply -f $KO_DATA_PATH/yaml/longhorn/default-data-locality.yaml || echo "longhorn set default-data-locality"


echo "higress config"
# echo "安装 Gateway API CRD"
# kubectl apply -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.4.0/experimental-install.yaml
# kubectl apply -f "$KO_DATA_PATH/yaml/higress-gateway.yaml"
# higress 可能未启动成功 导致crd未创建 job设置重试3次
kubectl apply -f $KO_DATA_PATH/yaml/higress-compressor.yaml --server-side
if kubectl -n kube-system get helmchart gateway-api-crd >/dev/null 2>&1; then
  echo "Gateway API CRD 由 HelmChart 管理，跳过重复导入"
else
  kubectl apply -f $KO_DATA_PATH/yaml/higress/v1.5.0/experimental-install.yaml --server-side
fi
# kubectl apply -f $KO_DATA_PATH/yaml/higress/v1.5.0/standard-install.yaml --server-side
kubectl apply -f $KO_DATA_PATH/yaml/higress/gateway.yaml --server-side || echo "已存在higress gateway"

# Higress controller 需要管理 Gateway API 实验资源；HelmChart 异步创建角色，角色不存在时跳过本次升级
if kubectl get clusterrole higress-controller-higress-system >/dev/null 2>&1; then
  kubectl auth reconcile -f - <<'EOF'
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: higress-controller-higress-system
rules:
  - apiGroups:
      - gateway.networking.x-k8s.io
    resources:
      - xbackendtrafficpolicies
      - xmeshes
    verbs:
      - get
      - watch
      - list
      - update
      - patch
      - create
      - delete
EOF
fi

echo "同步内置 BootstrapInstall"
kubectl apply -f "$KO_DATA_PATH/yaml/bootstrap-installations.yaml" \
  --server-side \
  -l 'w7.cc/bootstrap-builtin=true' \
  --prune-allowlist='addon.w7panel.com/v1alpha1/BootstrapInstall'


# echo "卸载异常面板"
# w7panel uninstall-store-panel

echo "开启Cilium和Hubble Prometheus指标"
if kubectl get crd helmchartconfigs.helm.cattle.io >/dev/null 2>&1 \
  && kubectl get helmchart cilium -n kube-system >/dev/null 2>&1; then
  kubectl apply -f - <<'EOF'
apiVersion: helm.cattle.io/v1
kind: HelmChartConfig
metadata:
  name: cilium
  namespace: kube-system
spec:
  valuesContent: |-
    prometheus:
      enabled: true
    hubble:
      enabled: true
      metrics:
        enableOpenMetrics: true
        enabled:
          - dns:query;ignoreAAAA;sourceContext=pod;destinationContext=pod
          - drop:sourceContext=pod;destinationContext=pod
          - tcp:sourceContext=pod;destinationContext=pod
          - flow:sourceContext=pod;destinationContext=pod
          - icmp:sourceContext=pod;destinationContext=pod
          - http:sourceContext=pod;destinationContext=pod
EOF
else
  echo "未发现K3s Cilium HelmChart，跳过开启Cilium和Hubble Prometheus指标"
fi

echo "新版metrics"
w7panel metrics:upgrade

# echo "升级权限菜单"
# w7panel qx-upgrade

echo "域名解析配置"
w7panel domain-config


echo "longhorn 升级到面板中"
w7panel longhornupgrade

# echo "安装/升级higress"
# helm upgrade --namespace "${NAMESPACE:-default}" w7panel-higress $KO_DATA_PATH/charts/w7panel-higress --install --timeout 600s

echo "clean tls params"

kubectl delete envoyfilter/higress-tls-params -n higress-system --ignore-not-found | echo "tls params not found"

echo "clear completed jobs and pod..."

kubectl get jobs -n default -o json \
  | jq -r '.items[]
    | select(
        any(.status.conditions[]?; (.type == "Complete" or .type == "Failed") and .status == "True")
      )
    | .metadata.name' \
  | xargs -r kubectl delete job -n default

echo "Deleting completed pods..."

kubectl get pods -n default -o json \
  | jq -r '.items[]
    | select(.status.phase == "Succeeded" or .status.phase == "Failed")
    | .metadata.name' \
  | xargs -r kubectl delete pod -n default
