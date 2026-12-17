> 本文描述旧 ZpkInstall 一次性任务。新版使用 addon.w7panel.com 的 Install/BootstrapInstall，旧记录须保留应用迁移。当前用法见 [Addon 安装与迁移](../../docs/src/development/api/addon.md)。

# ZpkInstall 一次性安装任务

HTTP `PUT /panel-api/v1/zpk/install` 保持原有参数、权限和同步响应；新增 CRD 通过同一安装服务执行。升级包含新 CRD 的 Server 后，按现有 CRD 初始化流程安装 schema，并由 Controller Manager 自动监听任务。必须先确保 CRD 已建立，再启动监听。

## 创建任务

在需要安装应用的集群创建 CR，主集群不会把任务转发到远程 CKM。以下 URL 和 identifie 需替换为实际制品信息；installOptions 与原 install API 的业务字段一致，可先通过现有 config API 获取。

```yaml
apiVersion: w7panel.w7.com/v1alpha1
kind: ZpkInstall
metadata:
  name: install-my-app-001
  namespace: default
spec:
  repoUrl: https://example.com/package
  releaseName: my-app
  installOptions:
    - identifie: my-app
      replicas: 1
      envkv:
        - name: MODE
          value: production
  ingressHost: app.example.com
  ingressClass: higress
```

`spec.namespace` 缺省使用 CR 的 namespace；制品声明的 Helm namespace、单实例名称及控制台 PreInstall 返回的 releaseName 仍按原安装逻辑生效，最终结果查看 status。

支持 ingressSeletorName（保留原 API 拼写）、ingressForceHttps、panelUrl、isTrandition、zipUrl、reinstall 等业务参数。CRD 不接收 clusterId 或执行 Kubernetes token、ServiceAccount、installId、HTTP 构建回调等运行时参数。修改 spec 会被拒绝，升级或重试需使用新的 metadata.name 创建任务。

## 私有制品凭据

第三方凭据不内嵌到 spec，使用 CR 同命名空间 Secret；引用不存在、key 缺失或为空时任务失败，即使 SecretKeySelector.optional=true 也不跳过认证。

```yaml
spec:
  # 与上例其他必填参数一起使用
  thirdpartyCDTokenRef:
    name: zpk-repository-credentials
    key: thirdpartyCDToken
  # 仅在制品仓库需要额外面板身份时设置
  panelTokenRef:
    name: zpk-repository-credentials
    key: panelToken
```

Secret 中 panelToken 只传给制品请求，不决定安装目标或 Kubernetes 权限；实际执行身份始终是本集群 Server。Secret 应由管理员通过安全渠道创建，避免把真实 token 提交到 Git。安装参数中的环境变量、镜像仓库密码也应谨慎保存，优先使用现有 Secret 引用能力。

## 权限

该任务可以安装集群级 Helm 资源、使用 Server 权限和运行安装脚本，因此创建权限等价于授权执行高权限安装。默认仅 founder 和系统 Server 账号可写；不增加 normal、super 或 api 的写权限。自定义通配 RBAC 的管理员需要自行审计既有授权。

内置 Server ClusterRole 已有全部资源权限，不额外扩大授权。使用自定义 Server Role 时，需在既有安装权限之外增加：

```yaml
- apiGroups: ["w7panel.w7.com"]
  resources: ["zpkinstalls"]
  verbs: ["get", "list", "watch"]
- apiGroups: ["w7panel.w7.com"]
  resources: ["zpkinstalls/status"]
  verbs: ["get", "update", "patch"]
```

只应向可信自动化账号授予 zpkinstalls 的 create/get/list/watch/delete 权限；不要授予提交方 status 写权限，以免绕过执行保护。

## 状态与中断

```sh
kubectl get zpkinstalls -n default
kubectl get zpkinstall install-my-app-001 -n default -o yaml
```

- Pending/空状态：尚未领取。
- Running：已经持久化执行 ID 和 installId，开始执行；每 30 秒更新心跳。
- Succeeded：与 HTTP install 的成功含义一致，安装动作已提交，不代表所有 Job 或工作负载就绪。
- Failed：安装服务失败，或凭据不可用；status.reason 提供分类，message 不回显原始制品错误中的敏感内容。
- Unknown：心跳超过 120 秒未更新，或执行完成结果未能持久化且后续心跳超时；不自动重放。

任务最多领取执行一次，但 Kubernetes 资源、外部安装绑定和 status 不属于同一事务，因此不承诺所有外部副作用恰好一次。心跳超时也不能证明旧进程已停止，Unknown 后先检查 AppGroup、Job、Helm release 和原执行进程，再决定是否新建任务。

删除任务不会卸载应用，也不是取消正在执行安装的可靠方式。任务不作为安装产物的 OwnerReference，不添加卸载 finalizer。需要卸载时继续使用原卸载流程。

CRD 不生成依赖 HTTP Request.Host 的构建成功回调；现有 BuildImageSuccess 方法没有执行业务。HTTP 入口仍保留其原有回调参数行为。


## 2026-12-04 dev-v1-token 合并说明

本分支的 Install/BootstrapInstall 类型、统一安装协调器、启停、重试、删除及接管行为采用 dev-v1 的实现；旧 `bootstrap`、`zpk/installcontroller`、`addon/workloads` 与 `migrate-addon-installs.sh` 已移除。

目标分支保留面板资源迁移至 `w7panel.com` 和 Setting 功能。当前任务分组与应用统一使用 AppGroup。升级入口仍调用 `migrate-legacy-crds.sh`，依次运行面板资源迁移、历史 API 组迁移和 `migrate-addon-crds.sh --apply`；addon 迁移以 `appgroups.w7panel.com` 校验已有应用。面板已带迁移完成标记时仍运行 addon 迁移，以恢复中断记录。迁移只接管声明并保留应用，旧安装 CRD 在确认完成后单独执行 `migrate-addon-crds.sh --cleanup` 清理，不在普通升级中自动删除。

迁移编排回归（模拟 kubectl，不连接集群）：

```sh
LOCAL_MOCK=true sh kodata/shell/migrate-legacy-crds_test.sh
LOCAL_MOCK=true sh kodata/shell/migrate-crd-groups_test.sh
LOCAL_MOCK=true sh kodata/shell/migrate-panel-crds_test.sh
```

第一个脚本验证调用顺序、显式迁移模式、失败中止和已有完成标记时的 addon 重试。安装控制器和类型回归使用 `LOCAL_MOCK=true make test TEST_PACKAGES='./common/service/k8s/addon/... ./common/service/k8s/zpk/logic/... ./k8s/pkg/apis/bootstrapinstallation/... ./k8s/pkg/apis/zpkinstall/...'`，使用仓库规定的项目内 Go 缓存。

## 平台管理应用关联

`ApplicationManager` 定义在 `k8s/pkg/apis/appgroup/v1alpha1`，Install 与 BootstrapInstall 引用同一类型；Addon 公共包只保留安装生命周期与身份协议。

Install、BootstrapInstall 和安装后的 AppGroup 均可记录：

```yaml
spec:
  manager:
    appgroup: site-publisher
    namespace: default
    addonUrl: https://zpk.w7.cc/zpk/respo/info/site-publisher
```

`appgroup` 是平台应用安装后的 AppGroup 名称，作为标签值最长 63 字符。`namespace` 不传时，面板管理入口使用 `default`；Seller 会传入登记时冻结的安装 namespace。`addonUrl` 仅用于创始人打开安装页面，不作为自动安装来源。

安装和实际更新时，将关联随安装参数写入业务实例 AppGroup；AppGroup 的创建、更新及控制器协调统一维护 `metadata.labels["w7panel.com/manager"]`。平台应用通过 `labelSelector=w7panel.com/manager=site-publisher` 查询关联实例；跨 namespace 查询仍受 RBAC 限制，用户列表需要核对资源归属。

关联不进入 `dependencies`，不影响安装、启停、卸载或业务运行，也不在平台应用缺失时阻塞 Install。单独修改 Install 的关联不触发 Helm 更新，也不单独查询和修改现有 AppGroup；关联在实际安装或更新时写入。应用升级未传入关联时保留已有管理关联。

直接市场安装若没有提供 manager，面板不会按制品名称猜测关联。安装调用方可通过安装参数 `manager` 提供同一对象，配置捕获也会保留它。无需改变原制品的依赖声明。

回归：`LOCAL_MOCK=true make test TEST_PACKAGES='-run Test.*Manager -count=1 ./common/service/k8s/addon/install ./common/service/k8s/zpk/logic'`；新用例为 `common/service/k8s/addon/install/manager_test.go`，只使用 fake Kubernetes。

Install 协调入口及启停处理不承担管理关联或标签同步，不为该关联提前读取 AppGroup。
