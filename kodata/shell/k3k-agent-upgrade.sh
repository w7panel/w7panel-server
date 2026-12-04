#!/bin/bash

# "microapp升级过需要更新crd"
# Higress CRD 由其 Chart 管理；只强制更新面板自有 CRD。
sh "$KO_DATA_PATH/shell/migrate-jobgroup-queueing.sh" || exit 1
for crd in "$KO_DATA_PATH"/crds/w7panel.com_*.yaml "$KO_DATA_PATH"/crds/addon.w7panel.com_*.yaml "$KO_DATA_PATH"/crds/microapp.w7.cc_*.yaml; do
  [ -f "$crd" ] || continue
  kubectl apply -f "$crd" --server-side --force-conflicts
done
if kubectl get jobgroups.w7panel.com image-build -n default >/dev/null 2>&1; then
  kubectl patch jobgroups.w7panel.com image-build -n default --subresource=status --type=merge -p '{"status":{"resources":null}}' || exit 1
fi
kubectl apply -f "$KO_DATA_PATH/yaml/jobgroup/image-build.yaml" --server-side --force-conflicts || exit 1
sh "$KO_DATA_PATH/shell/migrate-legacy-crds.sh" || exit 1

# CKM supplies these values only for child panel agents. Keep this separate
# from the service OIDC provider configuration: it controls browser login to
# the child panel and is written to the child cluster's login Settings entry.
configure_panel_oidc_login() {
  local enabled="${OIDC_PANEL_LOGIN_ENABLED:-true}"
  local discovery_url="${OIDC_PANEL_LOGIN_DISCOVERY_URL:-}"
  local client_id="${OIDC_PANEL_LOGIN_CLIENT_ID:-default}"
  local scopes="${OIDC_PANEL_LOGIN_SCOPES:-openid,profile}"
  local enabled_json scopes_json current

  if [[ -z "$discovery_url" ]]; then
    echo "OIDC_PANEL_LOGIN_DISCOVERY_URL is unset; skip child panel OIDC login configuration"
    return 0
  fi

  enabled_json="$(jq -cn --arg value "$enabled" '$value | ascii_downcase | if . == "true" then true elif . == "false" then false else error("must be true or false") end')" || {
    echo "OIDC_PANEL_LOGIN_ENABLED must be true or false" >&2
    return 1
  }
  scopes_json="$(jq -cn --arg value "$scopes" '$value | split(",") | map(gsub("^\\s+|\\s+$"; "")) | map(select(length > 0))')"
  if [[ "$scopes_json" == "[]" ]]; then
    echo "OIDC_PANEL_LOGIN_SCOPES must contain at least one scope" >&2
    return 1
  fi

  if current="$(kubectl get settings.w7panel.com loginconfigs -o json 2>/dev/null)"; then
    printf '%s' "$current" | jq \
      --arg discoveryURL "$discovery_url" \
      --arg clientID "$client_id" \
      --argjson enabled "$enabled_json" \
      --argjson scopes "$scopes_json" '
        .spec.data.providers = ((.spec.data.providers // []) | map(select(.type != "oidc")) + [{
          type: "oidc",
          enabled: $enabled,
          discoveryUrl: $discoveryURL,
          clientId: $clientID,
          scopes: $scopes
        }])
      ' | kubectl replace -f -
  else
    jq -n \
      --arg discoveryURL "$discovery_url" \
      --arg clientID "$client_id" \
      --argjson enabled "$enabled_json" \
      --argjson scopes "$scopes_json" '{
        apiVersion: "w7panel.com/v1alpha1",
        kind: "Setting",
        metadata: {name: "loginconfigs"},
        spec: {data: {providers: [
          {type: "we7-cloud", enabled: true, immutable: true},
          {type: "oidc", enabled: $enabled, discoveryUrl: $discoveryURL, clientId: $clientID, scopes: $scopes}
        ]}}
      }' | kubectl create -f -
  fi
}

configure_panel_oidc_login || exit 1

if ! kubectl get permissions.w7panel.com api >/dev/null 2>&1; then
  kubectl create -f "$KO_DATA_PATH/yaml/permission/api.yaml" || exit 1
fi

if ! kubectl create -f - <<'EOF'; then
kind: ConfigMap
apiVersion: v1
metadata:
  name: longhorn-volumes-config
data:
  customs: default-volume
  default: default-volume
EOF
  echo "longhorn-volumes-config 已存在"
fi

echo "创建默认pvc"
if kubectl get pvc default-volume -n default >/dev/null 2>&1; then
  echo "default-volume 已存在"
else
  kubectl create -f "$KO_DATA_PATH/yaml/default-volume.yaml"
fi

echo "配置 k3sconfigs-config setting..."
if ! kubectl get settings.w7panel.com k3sconfigs-config >/dev/null 2>&1; then
kubectl create -f - <<'EOF'
kind: Setting
apiVersion: w7panel.com/v1alpha1
metadata:
  name: k3sconfigs-config
spec:
  data:
    k3s.mode: "4"
EOF
fi


echo "更新higress"
helm upgrade higress $KO_DATA_PATH/charts/higress-2.1.6.tgz \
     --namespace higress-system \
     --create-namespace \
     --version v2.1.6 \
     --set global.ingressClass=higress \
     --set higress-core.gateway.replicas=1 \
     --set higress-core.gateway.resources.limits.cpu=0 \
     --set higress-core.gateway.resources.limits.memory=0 \
     --set higress-core.gateway.resources.requests.cpu=0 \
     --set higress-core.gateway.resources.requests.memory=0 \
     --set higress-core.controller.replicas=1 \
     --set higress-core.controller.resources.requests.cpu=0 \
     --set higress-core.controller.resources.requests.memory=0 \
     --set higress-core.controller.resources.limits.cpu=0 \
     --set higress-core.controller.resources.limits.memory=0 \
     --set higress-core.pilot.replicaCount=1 \
     --set higress-core.pilot.resources.requests.cpu=0 \
     --set higress-core.pilot.resources.requests.memory=0 \
     --set higress-console.replicaCount=0 \
     --set higress-console.resources.requests.cpu=0 \
     --set higress-console.resources.requests.memory=0 --install

echo "更新cert-manager"
helm get notes cert-manager -n cert-manager || helm upgrade cert-manager $KO_DATA_PATH/charts/cert-manager-v1.19.2.tgz \
     --kubeconfig=${KUBECONFIG_PATH} \
     --namespace cert-manager \
     --create-namespace \
     --version v1.19.2 \
     --set crds.enabled=true \
     --set prometheus.enabled=false \
     --set webhook.timeoutSeconds=4 \
     --install

echo "导入webhook公共CA"
if kubectl --kubeconfig=${KUBECONFIG_PATH} get namespace cert-manager >/dev/null 2>&1 && kubectl --kubeconfig=${KUBECONFIG_PATH} get crd certificates.cert-manager.io >/dev/null 2>&1 && kubectl --kubeconfig=${KUBECONFIG_PATH} get crd clusterissuers.cert-manager.io >/dev/null 2>&1; then
     kubectl --kubeconfig=${KUBECONFIG_PATH} apply -f $KO_DATA_PATH/yaml/webhook-ca.yaml
     kubectl --kubeconfig=${KUBECONFIG_PATH} apply -f $KO_DATA_PATH/yaml/w7panel-root-ca.yaml
     helm upgrade cert-manager-csi-driver $KO_DATA_PATH/charts/cert-manager-csi-driver-v0.16.0.tgz \
          --kubeconfig=${KUBECONFIG_PATH} \
          --namespace cert-manager \
          --install \
          --wait
     helm upgrade cert-manager-lego-webhook $KO_DATA_PATH/charts/cert-manager-lego-webhook-1.6.2.tgz \
          --kubeconfig=${KUBECONFIG_PATH} \
          --namespace cert-manager --install --wait --timeout 5m \
          --set certManager.namespace=cert-manager \
          --set certManager.serviceAccountName=cert-manager
else
     echo "cert-manager未就绪，跳过webhook公共CA和CSI Driver"
fi

echo "更新cert-manager w7-letsencrypt-prod"

kubectl get ClusterIssuer/w7-letsencrypt-prod || kubectl --kubeconfig=${KUBECONFIG_PATH} apply -f - <<EOF
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: w7-letsencrypt-prod
spec:
  acme:
    # The ACME server URL
    server: https://acme-v02.api.letsencrypt.org/directory
    # Email address used for ACME registration
    email: 446897682@qq.com
    # Name of a secret used to store the ACME account private key
    privateKeySecretRef:
      name: w7-letsencrypt-prod
    # Enable the HTTP-01 challenge provider
    solvers:
      - http01:
          ingress:
            class: higress
EOF
           

echo "更新EnvoyFilter"
kubectl --kubeconfig=${KUBECONFIG_PATH} apply -f - <<EOF
apiVersion: networking.istio.io/v1alpha3
kind: EnvoyFilter
metadata:
    name: higress-gateway-global-route-config
    namespace: higress-system
spec:
    configPatches:
        -
            applyTo: NETWORK_FILTER
            match:
                context: GATEWAY
                listener:
                    filterChain:
                        filter:
                            name: envoy.filters.network.http_connection_manager
            patch:
                operation: MERGE
                value:
                    typed_config:
                        '@type': >-
                            type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
                        skip_xff_append: true
                        xff_num_trusted_hops: 2
        -
            applyTo: ROUTE_CONFIGURATION
            match:
                context: GATEWAY
            patch:
                operation: MERGE
                value:
                    request_headers_to_add:
                        -
                            append: false
                            header:
                                key: x-real-ip
                                value: '%REQ(X-Forwarded-For)%'
                        -
                            append: false
                            header:
                                key: X-Forwarded-Proto
                                value: '%REQ(X-Forwarded-Proto)%'
EOF



# echo "升级站点管理"
# w7panel sitemanager-upgrade --version=1.0.26 --identifie=w7_php --is-agent=true
# w7panel sitemanager-upgrade --version=1.0.26 --identifie=w7_go --is-agent=true
# w7panel sitemanager-upgrade --version=1.0.26 --identifie=w7_nodejs --is-agent=true
# w7panel sitemanager-upgrade --version=1.0.26 --identifie=w7_python --is-agent=true
# w7panel sitemanager-upgrade --version=1.0.25 --identifie=w7_sitemanager --is-agent=true
# add k3sconfigs/config

if [[ -n "${DEPLOYMENT_NAME:-}" ]]; then
  echo "等待面板 Deployment 和新 webhook 就绪"
  kubectl rollout status deployment/"${DEPLOYMENT_NAME}" --timeout=300s || exit 1
  for _ in $(seq 1 60); do
    if kubectl get mutatingwebhookconfiguration "${DEPLOYMENT_NAME}-webhook" >/dev/null 2>&1 && \
       kubectl get mutatingwebhookconfiguration "${DEPLOYMENT_NAME}-crd-webhook" >/dev/null 2>&1; then
      break
    fi
    sleep 2
  done
  kubectl get mutatingwebhookconfiguration "${DEPLOYMENT_NAME}-webhook" >/dev/null 2>&1 || exit 1
  kubectl get mutatingwebhookconfiguration "${DEPLOYMENT_NAME}-crd-webhook" >/dev/null 2>&1 || exit 1
  kubectl delete mutatingwebhookconfiguration \
    "${DEPLOYMENT_NAME}-agent-webhook" \
    "${DEPLOYMENT_NAME}-agent-crd-webhook" \
    --ignore-not-found
fi

kubectl get jobs -n default -o json \
  | jq -r '.items[]
    | select(
        any(.status.conditions[]?; (.type == "Complete" or .type == "Failed") and .status == "True")
      )
    | .metadata.name' \
  | xargs -r kubectl delete job -n default
