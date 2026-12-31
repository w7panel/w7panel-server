# W7Panel 后端

基于 Go + Gin 的 Kubernetes 云原生应用管理平台后端服务。

Helm 的 Release 记录与资源创建客户端统一使用本次操作的目标 namespace；模板省略 `metadata.namespace` 时，应用资源仍创建到目标空间。Helm 安装 Job 在面板空间执行，保留面板账号与目标应用空间的分离。

Install 和 AppGroup 支持 `spec.manager: {appgroup, namespace, addonUrl}` 记录独立的平台管理应用，安装及实际更新时写入关联，AppGroup 创建、更新及控制器维护标签 `w7panel.com/manager`，值为管理应用的 AppGroup 名称。关联仅用于管理入口，不参与安装依赖；关联变更不触发重装。详见 [安装 CRD](docs/zpk-install-crd.md)。

## 技术栈

- **Go 1.26** - 编程语言
- **Gin** - Web 框架
- **w7-rangine-go** - 应用框架
- **Kubernetes** - 容器编排

## 项目结构

```
w7panel/
├── app/                         # 业务应用模块
│   ├── application/             # 控制台、HTTP 控制器等基础应用能力
│   ├── auth/                    # 认证授权相关功能
│   ├── k3k/                     # CKM 资源同步回调
│   ├── k3s-registry/            # K3s 镜像仓库和容器运行时相关能力
│   ├── metrics/                 # 监控指标相关功能
│   └── zpk/                     # 应用包、站点和部署逻辑
├── common/                      # 公共基础模块
│   ├── accessor/                # 数据访问接口封装
│   ├── dao/                     # 数据访问对象
│   ├── entity/                  # 数据实体定义
│   ├── helper/                  # 通用工具函数
│   ├── middleware/              # HTTP 中间件
│   └── service/                 # Kubernetes、Helm、镜像仓库等公共服务
├── dev-tools/                   # 开发、构建、测试和代码生成工具
│   ├── .cnb.yml                 # CNB 构建流水线配置
│   ├── hack/                    # 代码生成等开发辅助脚本
│   │   └── codegen/             # Kubernetes client/codegen 工具链
│   └── scripts/                 # 本地构建、启动、清理、测试和 CLI 包装脚本
├── docker/                      # 镜像构建相关实验和 Kaniko 配置
├── k8s/                         # 项目自定义 Kubernetes API 和生成客户端
│   ├── crds/                    # CRD 源定义
│   └── pkg/                     # API 类型、clientset、informer、lister 等代码
├── kodata/                      # 运行时静态资源目录
│   ├── assets/                  # 前端静态资源和图标
│   ├── charts/                  # 内置 Helm Chart 包
│   ├── crds/                    # 内置 CRD 清单
│   ├── plugin/                  # 插件和编辑器资源
│   ├── shell/                   # 运行时安装、升级和集群操作脚本
│   ├── wasm/                    # Wasm 插件资源
│   └── yaml/                    # 内置 Kubernetes YAML 模板
├── config.yaml                  # 默认配置文件
├── go.mod                       # Go 模块依赖定义
└── main.go                      # 服务启动入口
```

## 开发约定

- 第三方依赖包统一通过 Go Modules 管理，新增依赖使用 `go get` 并提交 `go.mod`、`go.sum` 的变更。
- 禁止将第三方依赖源码复制到本项目目录下使用；确需修改第三方代码时，应优先通过上游 PR、fork 后使用 `replace` 或独立模块方式处理。
- 涉及操作系统、CPU 架构或容器运行时差异的代码，必须使用 Go build tag 隔离平台相关实现，避免影响其他平台编译。
- Linux-only 能力应放在 `//go:build linux` 文件中，并提供必要的非 Linux stub 或降级实现，保证本项目在非 Linux 开发环境下可编译。
- 开发、调试、构建、代码生成和一次性维护脚本统一放在 `dev-tools/` 下，不要散落在业务目录或项目根目录。
- `kodata/` 只存放运行时需要随程序分发的静态资源、Chart、CRD、脚本和模板，禁止放置本地构建产物、临时文件、缓存文件或开发工具输出。
- 普通面板升级 Job 的 `kodata/shell/upgrade.sh` 与子集群升级脚本 `kodata/shell/k3k-agent-upgrade.sh` 对面板自有 CRD 使用 server-side apply `--force-conflicts`；Higress CRD 由其 Chart 管理，不由该步骤覆盖；存在 gateway-api-crd HelmChart 时也跳过实验版 Gateway API 清单的重复导入。发布修复时须重新构建面板镜像并更新安装器引用，单改源码不会改变已发布的升级 Job。

## 快速开始

### 环境要求

- Go 1.26+
- Kubernetes 集群

### 开发模式

```bash
# 设置环境变量
export BASE_DIR=/home/wwwroot/w7panel-dev

# 编译
cd $BASE_DIR/w7panel
go build -o ../dist/w7panel .

# 启动服务
cd $BASE_DIR/dist
CAPTCHA_ENABLED=false \
LOCAL_MOCK=true \
KO_DATA_PATH=$BASE_DIR/dist/kodata \
KUBECONFIG=$BASE_DIR/kubeconfig.yaml \
./w7panel server:start
```

### 环境变量

| 变量 | 默认值 | 说明 |
|------|--------|------|
| `LOCAL_MOCK` | true | 开发模式 |
| `CAPTCHA_ENABLED` | true | 验证码开关 |
| `KO_DATA_PATH` | ./kodata | 静态资源路径 |
| `KUBECONFIG` | ./kubeconfig.yaml | K8S 配置 |
| `W7PANEL_HTTP_SERVER_PORT` | 8000 | HTTP 端口 |
| `BOOTSTRAP_ALLOWED_SOURCE_HOSTS` | - | 额外允许的预装制品源主机，多个值以逗号分隔；内置允许 `zpk.w7.cc` 和 `zpk.fan.b2.sz.w7.com` |

### 工作负载根 CA 注入

Pod 模板添加 `app.w7panel.com/inject-root-ca: "true"` 注解后，Admission Webhook 会将集群
`w7panel-root-ca-issuer` 的 CA 挂载到独立源目录，并通过最先执行的 initContainer 将
公共 CA bundle 与面板 CA 合并为 `/var/run/w7panel-root-ca/ca.crt`。所有普通容器和
原有 initContainer 只读挂载这个合并后的 bundle，并注入常见 TLS 客户端识别的环境变量：

- Go、OpenSSL、PHP stream、Ruby：`SSL_CERT_FILE`
- curl（包括 PHP 容器内的 curl CLI）：`CURL_CA_BUNDLE`
- Python requests：`REQUESTS_CA_BUNDLE`
- Node.js：`NODE_EXTRA_CA_CERTS`
- Git、AWS SDK/CLI、gRPC C-core：对应的 CA 环境变量

注入会将上述 CA 文件环境变量指向合并 bundle，使应用在信任面板 CA 的同时保留公网
HTTPS 信任；已有的 `SSL_CERT_DIR` 会保留。该注解是通用 Pod 能力，不依赖
`w7panel-cloudnoauth` 或其他 Sidecar。生成 bundle 的 initContainer 默认使用当前
w7panel 镜像，也可通过 `app.w7panel.com/root-ca-bundle-image` Pod annotation 指定镜像。该镜像必须包含
`/bin/sh`、`cat`、`chmod` 和 `/etc/ssl/certs/ca-certificates.crt`。JVM 使用独立的 JKS/PKCS12 truststore，不属于此 PEM
环境变量注入范围，需要应用镜像预装 truststore 或单独注入
`JAVA_TOOL_OPTIONS`。

## 主要功能

- **应用组访问地址** 控制器沿用原有 Ingress 聚合逻辑，将地址写入 `status.network.domains`，保留 `status.network.defaultDomain`。OIDC 回退只读取前者。主面板和子面板在发布最终 CRD 后自动运行 `kodata/shell/migrate-appgroup-domains.sh --apply`，仅补齐缺失的网络状态字段，保留原有标签和注解。
- **应用组域名模板** - 设置 `spec.network.domainTemplate: "abc.*.w7.com"` 后，Ingress Webhook 按实际 Service 归属检查新增或变更的域名绑定和附加域名。空值不限制，制品升级保留配置。

- **WebDAV 文件管理** - 容器内文件在线管理
- **压缩/解压** - 支持 zip, tar, tar.gz, tar.xz
- **权限管理** - chmod, chown 操作
- **应用部署** - Helm, Docker Compose, YAML
- **预装制品协调** - 通过自包含的 BootstrapInstall 按版本、重试和并发策略复用 ZPK/AppGroup 安装
- **制品订单通知** - 安装时将应用域名和规范化应用标识写入制品 ticket，并在安装完成后通过 ticket 传给市场订单链路
- **制品安装冲突处理** - 配置读取和安装接口统一解析仓库返回的订单绑定冲突；域名冲突返回原绑定域名，应用引用冲突返回原面板地址及原应用标识，支持跳转原面板定位应用或在用户确认后以受控 `reinstall` 覆盖旧绑定；升级始终校验应用标识
- **制品集群等级校验** - 配置读取接收制品服务按分类汇总的 `support_cluster` 并透传给安装页，由前端结合当前集群等级统一判断，覆盖制品市场、制品开发、依赖安装和直达链接
- **制品跨应用更新** - 新制品标识与原应用不同时，配置接口仍返回已有 AppGroup 名称，供安装界面读取原实例保存的参数
- **应用启动参数依赖** - ZPK 配置接口保留启动参数的 `module_name`，安装页优先从当前安装列表解析对应应用参数，再查询已安装的外部依赖
- **旧应用的外部依赖地址** - 按标识未找到 Deployment 时，通过已部署的 AppGroup 查询 Helm 参数。若缺少 `HOST` 或 `PORT`，按组内记录读取同空间 Deployment 补齐地址和端口，保留 Helm 已有参数，无需修改旧应用标签。
- **制品静态状态** - 静态状态接口同时返回回源根地址和完整 `respoUrl`，完整地址保留订单查询参数供制品授权检查使用
- **应用资源跟踪** - 新建应用和制品安装时声明分组。控制器首次为独立应用创建同名 AppGroup 时仍写入分组标签。后续更新和已有分组的启动扫描只同步状态，不回填丢失的 `w7panel.com/group-name` 标签。外部控制器管理的工作负载只同步到已有分组，相关 Service 由原控制器管理。
- **应用依赖关系** - AppGroup 通过 `spec.dependencies` 保存具体依赖实例；MicroApp Controller 根据每个 MicroApp 的 `w7panel.com/group-name`，将所属 AppGroup 的依赖重建为 `w7panel.com/depends.appgroup.<groupName>`，供面板直接反查关联入口和应用摘要。依赖标签直接拼接完整目标组名，最多 46 个字符。升级时由 `--dependencies` 重建两类资源的索引，运行时只维护新前缀。
- **应用类型索引** - ZPK 与 Helm 创建 AppGroup 时写入 `w7panel.com/addon-type` 标签，存量对象通过元数据迁移命令补齐。
- **应用动态值来源** - `/panel-api/v1/zpk/config?runtimeContext=true&groupName=<appgroup>` 根据已安装 AppGroup 的 `spec.install.zpkUrl` 请求并透传 ZPK 动态值，不依赖目标应用是否创建 MicroApp，也不生成安装配置
- **集群管理** - 节点、资源对象管理
- **网关插件权限** - 为创始人默认权限注册网关插件查看、新建、编辑和删除菜单权限
- **插件微应用入口过滤** - 顶部微应用接口根据 MicroApp 的 `addon.w7panel.com/manifest-type=gateway-plugin` 注解排除插件，避免出现在顶部菜单和“应用直达”列表
- **顶部微应用角色判定** - 顶部入口只统计 `founder`、`super`、`normal` 面板角色对应的 Binding，功能菜单分组不参与多角色判定

### BootstrapInstall 预装制品

控制器在 `k8s.watch=true` 时随共享 Controller Manager 启动。每个 BootstrapInstall 直接声明制品、目标和执行策略，不再依赖 BootstrapProfile。BootstrapInstall 和 Install 在 AppGroup 部署完成（`status.install.phase=deployed`）后进入 Ready，无需等待工作负载就绪。安装 Lease 会持有到真实部署完成、失败或超时。CRD 清单位于 `kodata/crds/addon.w7panel.com_bootstrapinstalls.yaml`，详细设计见 [BootstrapInstall 预装制品方案](../docs/src/development/api/addon.md)。

`spec.strategy.maxRetries` 未填写时默认重试 3 次；显式设置为 `0` 时不重试。首次安装中由 Bootstrap 创建的 AppGroup 部署失败或超时时，Controller 会先请求删除失败实例，待 AppGroup 标准卸载流程完成后重新安装；已有应用更新失败或超时则保留现有应用。非 Bootstrap 所有的同名 AppGroup 不会被自动删除。

当前自动安装执行器仅支持 HTTPS ZPK 源。`type` 未填写时默认为 `ZPK`，其他类型会被 Installation 校验拒绝。ZPK 可通过 `installOptions.helmValues` 提供安装参数。Controller 在 BootstrapInstall 被协调且 AppGroup Ready 时检查版本：固定 `artifact.version` 会先与 AppGroup 已安装版本进行本地比较，相同则不请求 ZPK；不一致以及版本留空或为 `latest` 时，才通过 ZPK 制品信息接口查询可用版本。请求使用有效的 `is_upgrade` 和 `cur_version` 参数，不再发送已废弃且服务端未使用的 `check_upgrade`。没有更新后不会安排定期检查，检测失败会在 1 分钟后重试。空版本或 `latest` 仅自动升级到更高版本，固定版本在不一致时收敛到该版本，也可用于回退。不需要 `revision` 手动触发。更新、停启和删除按目标 namespace 与实际应用名操作 AppGroup，不要求安装声明独占归属；删除 BootstrapInstall 后由 AppGroup Controller 完成实际卸载。内置允许 `zpk.w7.cc` 和 `zpk.fan.b2.sz.w7.com`，其他 HTTPS 主机需显式配置：

```yaml
# 持续跟踪最新版（version 留空也具有相同行为）
artifact:
  version: latest

# 收敛到指定版本（也可用于回退）
artifact:
  version: "1.2.3"
```

Bootstrap Controller 使用 ServiceAccount Token 作为 ZPK 安装的集群内 Kubernetes 访问凭证，但不会通过 `X-W7Panel-Token` 将该凭证发送给 ZPK 制品源，也不会将其作为面板用户身份写入 AppGroup 的 `w7.cc/create-username` 或 `w7.cc/create-role` Label。

```bash
export BOOTSTRAP_ALLOWED_SOURCE_HOSTS=zpk.example.com,registry.example.com
```

## 维护命令

```bash
# 将旧 kube-system/coredns-custom 私有 DNS 配置迁移为 PrivateDNS CRD
w7panel privatedns-upgrade

# 如需用旧 CoreDNS 配置覆盖已有 PrivateDNS CRD
w7panel privatedns-upgrade --overwrite
```

### 内置 BootstrapInstall

升级脚本会应用 `kodata/yaml/bootstrap-installations.yaml`，安装以下内置应用：

- `w7panel-higress`：Higress
- `w7panel-certmanager`：CertManager

默认清单不再预装插件类型应用。维护命令为：

```bash
# 创建或更新内置预装清单
kubectl apply -f "$KO_DATA_PATH/yaml/bootstrap-installations.yaml" --server-side --prune \
  -l 'w7.cc/bootstrap-builtin=true' \
  --prune-allowlist='addon.w7panel.com/v1alpha1/BootstrapInstall'

# 查看安装状态
kubectl get bootstrapinstalls
```

BootstrapInstall 的创建、spec 变更或 Controller 启动扫描会触发版本检查，Ready 后不做周期轮询。内置声明通过 `w7.cc/bootstrap-builtin=true` 标签限定清理范围；升级脚本会删除带该标签但已不在清单中的 Installation，用户自建声明不受影响。更新失败沿用 `maxRetries`；达到上限后停止主动协调，冷却 10 分钟后可由下一次外部协调事件重新尝试。

## API 接口

集群概览通过 `GET /panel-api/v1/metrics/usage/disk?scope=pvc` 使用调用者凭据分页读取所有空间的已绑定 PVC。按空间和 PVC 名去重汇总 Kubelet 用量。后台分批读取 local-path 目录，Longhorn 仅在缺测时按卷读取 `actualSize` 作为估算。集群和应用组通过 `common/service/k8s/metrics/collector.SummaryReader` 共用节点采集、卷绑定校验和 Agent 定位。`metrics/pvc` 独立负责集群统计，Longhorn 与本地卷并行查询，最多 3 个节点同时扫描，每节点最多并行 2 批，每批最多 32 个目录。按面板会话、生效权限和卷集合缓存整轮结果。接口最多等待 8 秒，超时返回 `refreshing=true`。沿用上次完成的读数时同时标明 `stale=true`，首次超时只给出总容量和卷数，不发布中间用量。只有全部实测时 `disk.usage` 才有值，其余场景分别返回实测和估算小计、覆盖数量和对应容量。无参数的存储设备接口保持原逻辑。详见[指标接口](../docs/src/development/api/metrics.md)。

详见 [API 文档](../docs/api/README.md)

## 测试

```bash
# 运行 API 测试
cd $BASE_DIR/tests
bash webdav.sh

# 运行压缩功能测试
bash compress.sh
```

## 相关文档

- [部署文档](../docs/deployment/README.md)
- [开发指南](../docs/development/README.md)
- [测试文档](../docs/testing/README.md)

### Helm 更新保留 PVC 容量

公共 `Helm.Upgrade` 使用 post-renderer 扫描渲染后的独立 `kind=PersistentVolumeClaim`，按资源 namespace（缺省使用 Release namespace）及名称查询现有 PVC，将待提交容量设为当前 `spec.resources.requests.storage`。新增 PVC 保留 Chart 容量；PVC 读取、解析或修改出错时记录 slog.Warn，保留该资源原始清单并继续；整份清单读取失败时返回原始清单，不阻断 post-render。Go SDK 和 Job 内 `helmgo` 更新共用该入口。历史 values 不修改，修正后的清单由 Helm 保存。应用更新不承担已有 PVC 扩容，扩容通过存储管理执行。StatefulSet 的 volumeClaimTemplates 与 Helm hook 资源不在本处理范围内。

### Helm post-render 扩展入口

`Helm.Upgrade` 统一调用 `newUpgradePostRenderer`，由 `helmPostRenderer` 按注册顺序执行各个 `postrender.PostRenderer`。前一个处理器输出作为下一个输入；错误或空输出立即中止。PVC 容量保护作为第一个处理器注册，后续需求在同一入口追加处理器，无需修改 Upgrade 的接入代码。
# 镜像源 API

- `GET /panel-api/v1/registry/registries`：读取镜像源 YAML，响应为纯文本。
- `PUT /panel-api/v1/registry/registries`：请求体为 `{"data":"<YAML>"}`；主集群保存到 `registries` ConfigMap，K3K 子集群保存到 `/etc/rancher/k3s/registries.yaml`。

### CKM 独立应用边界

面板仅保留通用 OIDC 登录、用户信息与实例资源同步；CKM 列表、详情和实例管理由 CKM 应用承担。删除内置 CKM CRD 类型、CKM/CVM 列表与详情 API、`/auth/ckm-session` 及旧实例 K8s Token 登录。实例面板通过 OIDC 获取 Panel Token；`W7PANEL_AUTH_MODE` 不再参与认证，Makefile 不再传递该变量。Registry 内部 ServiceAccount Basic 认证仍保留。

- 同步移除没有代码读取的 `cvm.enabled` / `CVM_ENABLED` 配置。

### 2026-11-09 新版 ZPK 服务参数

制品启动参数使用 `platform.startParams`；端口从 `platform.container-v2[].ports[].containerPort` 读取，跳过初始化容器。内部应用通过 `module_name` 与 `%HOST%` / `%PORT%` 引用目标服务，安装页逻辑保持不变。回归方法见根目录 `tests/README.md` 的“新版 ZPK 子应用服务引用回归”。

### 2026-11-10 安装参数与 Job 状态

接收 ZPK `install_formulas[].ports` 获取目标子应用真实端口，避免 `%PORT%` 读到主应用端口；需配套更新 ZPK。AppGroup 对 Job 的失败判断使用 `Failed=True` 条件，创建及重试阶段不再提前报告失败。前端接口与状态字段保持不变。

### 安装任务 Job 日志

`helmgo` 开启 `Helm.InstallationLog(slog.Default())`，将本次 Helm 安装/升级实际新建 Job 的日志通过主流程的 slog 合并进主安装 Pod 容器日志，现有安装日志框直接显示。来源取 Job 注解 `w7.cc/title`，没有标题则取 Job 名称；正文不加 Job/容器前缀，保留原日志时间戳，任务分隔线保留标题或 Job name；以开始、完成或失败分隔线区分任务，并行任务保留实时交错输出。hook 删除前限时收尾，普通 Job 不增加 Helm 等待语义；暂停手动任务和历史 Job 不采集。不新增 API 或永久日志存储。

### Helm 服务源码

`common/service/helm/` 集中维护 Helm 客户端、Chart 定位、Release 操作、升级渲染及安装 Job 日志，Kubernetes 连接由同级 `common/service/k8s/` 提供。对应测试与实现同目录；原 k8s 根目录的 Helm 文件已迁移。内部调用统一使用 `helmservice.NewHelm(sdk)`。

应用实例入口可携带 namespace；MicroApp info/frontprops 与 ZPK runtimeContext 查询支持 namespace 参数，具名代理使用 `/panel-api/v1/namespaces/:namespace/microapp/:name/proxy/*path`。非 default 实例沿用当前用户 Kubernetes 权限，不回退其他命名空间的同名应用。

### 制品内部启动参数引用

普通制品与 `deploy://console/...` 控制台制品共用安装后端的内部启动参数引用解析。调用方提交各应用的输入值，引用同一制品主应用或子应用的参数由后端按 `module_name` 与 `values_text` 解析，支持多级引用；外部应用依赖仍由面板安装 UI 填充，Seller 不查询外部依赖。PVC、域名及其他安装选项继续沿用现有请求结构。

安装默认值与原生选项准备对面板页面和 API 调用统一执行，不依赖目标用户名是否存在。安装执行上下文不再保存额外 OwnerUsername，也不按该字段追加应用归属限制；应用可见性沿用面板及 Kubernetes 的 namespace 权限。API 调用仍不向应用传入 API 客户端凭据。

启动参数转换集中维护在 `common/service/k8s/zpk/logic/types/start_params.go`，默认值与安装选项在加载制品后统一准备，内部引用在全部应用输入合并后解析。升级历史数据读取仍由安装流程负责。

内部引用沿用安装 UI 的查找顺序：先匹配来源参数名，再匹配来源声明的完整占位符别名。后端保留原始声明，避免实际输入覆盖后丢失别名。例如主应用 `global.cluster.storageSize` 声明 `%STORAGE_SIZE%`，文档子应用 `persistence.size` 可通过 `module_name` 和 `%STORAGE_SIZE%` 引用主应用；最终 Helm 值保留 `2Gi` 单位。请求和响应字段不变。


内部参数只有声明了 `module_name` 且来源属于同一制品时才由后端解析；模板为空或不含占位符时按目标同名参数读取来源。应用标识按安装 UI 规则统一大小写与下划线/连字符。没有 `module_name` 的普通参数不回退，外部依赖沿用 UI 提交值，已解析域名保留既有转换结果。

### AppGroup 元数据升级

安装和升级按 `w7panel.com/addon-type` 维护应用类型。面板直接生成的工作负载使用 `addon.w7panel.com/start-params` 保存制品启动参数声明。通过 `helm_url` 安装时，工作负载是否带有该注解由 Chart 决定。安装票据和卸载计划由面板维护，制品不能覆盖。

面板标准字段使用 `w7panel.com/`，制品扩展使用 `addon.w7panel.com/`。制品通过 `app.w7panel.com/` 声明 Pod 运行注解。后端读取 Pod 时优先使用新键，仅在新键缺失时读取同名的 `w7.cc/` 旧键。Webhook 处理 `create-pod`、`lxcfs`、`inject-root-ca` 和 `root-ca-bundle-image`。节点驱逐页直接查询 Kubernetes 并检查 Pod 的删除保护。GPUStack 识别旧 Pod 的分组标签。任务来源使用 `w7panel.com/job-source`。面板原生任务组和资源归属标签保留面板前缀。

主面板和子面板升级时，`migrate-legacy-crds.sh` 统一调用 `sh kodata/shell/migrate-appgroup-metadata.sh --all --apply`，按完成标记迁移 AppGroup、MicroApp、网关插件和存量应用注解。去掉 `--apply` 可预览待迁移项。升级不迁移启动参数注解，已有的新旧键均保持原样。保留已有新值、旧注解和 TLS 证书备份。CronJob 同步补齐后续 Job 的元数据，迁移不改 Pod 模板。Helm Release 仍通过 `--helm-releases` 单独处理。详见[制品 AppGroup 元数据](../docs/src/development/api/zpk.md#制品-appgroup-元数据)。

检测到 WasmPlugin CRD 后自动执行 `--gateway -n higress-system --apply`，成功后记录 `w7panel.com/gateway-metadata-migration-complete`。未安装时跳过，下次升级再检查。仅在新旧规则注解均缺失且已有匹配规则时补写规则支持标记。迁移清理两个旧启停注解，保留 WasmPlugin 的 `spec`。

### Addon 安装资源（2026-12-03）

安装资源已迁至 `addon.w7panel.com/v1alpha1`：BootstrapInstall（Cluster）和 Install（Namespaced），替代旧 BootstrapInstallation/ZpkInstall 资源。共用购买用户授权、缺失重装、删除卸载及 enabled 停用恢复；Install 强制使用记录命名空间。新集群使用 `kodata/crds/addon.w7panel.com_*.yaml`；普通及子面板升级脚本导入新 CRD 后自动执行 `kodata/shell/migrate-addon-crds.sh --apply`，迁移安装声明并保留现有应用；旧 CRD 通过独立的 `--cleanup` 模式清理，不提供 `--check`。字段、版本策略和完整步骤见 [Addon 安装与迁移](../docs/src/development/api/addon.md)。

扩展注册入口位于 `common/service/k8s/addon/setup.go`，安装声明协调与生命周期实现位于 `common/service/k8s/addon/install`；`common/service/k8s/zpk` 只承担制品获取、解析、授权与安装升级执行，不注册安装声明控制器。

旧安装记录的迁移前置检查由 `kodata/shell/migrate-addon-crds.sh` 执行；控制器不扫描旧记录，不进行全局迁移阻塞。迁移脚本等待标准面板 Deployment 滚动更新完成，保持面板服务运行。旧脚本中断后若副本仍为零且保留 migration-replicas 注解，尝试恢复原值；非标准部署手动停止控制器后使用 `--controllers-stopped`。脚本确认旧记录实际退役后才解除对应新记录冻结，重试可从冻结新声明恢复。

`addon/install` 文件按职责命名：`reconciler.go` 为状态机，`records.go` 为两类安装记录的显式读写适配，`policy.go` 为配置校验与版本策略，`suspend.go`/`suspend_pods.go` 为停用恢复；`installer.go` 合并声明参数及凭据引用适配，调用 ZPK ExecuteInstall 与 UpdateInstall，安装入口内部解析用户和授权；用户购买授权、制品加载与启动参数解析归 ZPK，`lease.go` 负责并发协调。

Addon 安装统一解析命名空间：Install 取 metadata.namespace，BootstrapInstall 省略目标 namespace 时默认 default；目标命名空间须事先存在。控制器不主动创建 Namespace，公共 Helm 原有自动创建逻辑保持不变。两个 Reconciler 共享真实 Client 和 Lease 协调器，通过 records.go 显式读写安装记录。

安装 Job 使用面板部署 namespace 与 `SERVICE_ACCOUNT_NAME` 对应账号；Helm 的 `--namespace`、AppGroup、应用工作负载及 release 记录使用声明的目标 namespace。Addon 应用运行账号为目标 namespace 的 `default`，不会继承面板安装账号。安装 Job 的实际位置写入 AppGroup 的部署任务记录，通过目标 namespace 和应用名称关联状态及卸载清理。回归用例集中在根 `tests`，运行 `python3 tests/run_install_job_tests.py --isolated`。

声明参数变化复用原 ZPK 更新流程，固定版本继续按指定版本安装；自动检查更新由 ZPK UpdateInstall 判断版本并复用执行流程。两类新声明默认 Auto，迁移脚本保留存量声明的显式策略。

BootstrapInstall 与 Install 均要求用户提供完整根/子应用安装参数，删除 completeInstallOptions 及 Defaults 自动补齐。控制器将提交和成功摘要分别保存到声明的 `status.pendingConfigDigest`、`status.appliedConfigDigest`。停用快照保存在原声明的 `status.suspendedHPAs` 和 `status.suspendedPods`。升级时先同步 Install 和 BootstrapInstall CRD。AppGroup 保留 `w7panel.com/addon-record` 来源引用，不写入或校验根应用独占归属。内置 Bootstrap YAML 显式提供安装项。

存量迁移仅转换记录、保留现有应用并迁移引用凭据；旧 CRD 无持久用户/购买绑定，脚本不查询用户、不提供映射、不判断用户授权冻结。旧 Bootstrap 缺少根安装项时仅补 identifie 和 replicas: 1，保留已有选项、零副本及 Helm values，不推断环境参数；恢复计划采用相同处理。

每次安装/更新/重试先持久化独立的 `status.installId`，同一次等待沿用该 ID，连续跟随 latest 更新不会复用旧 Job。Manual 显式版本更新失败保留待更新意图，按策略重试；ZPK 不检查安装声明独占归属，单例或市场改名后直接沿用原安装流程，不额外查询实际目标。

若安装或更新失败，AppGroup 仍在等待状态未知的旧 Job，新声明会触发控制器检查部署记录。确认所有未完成工作负载均为已消失的 Job 后，在原 AppGroup 上重新执行并重新计时。查询失败或仍有 Job 存在时不会重复提交。AppGroup 准入校验归属标签合法且不可变，不要求对象名与命名空间前缀匹配。

Addon 失败恢复：首次安装在同一 generation 耗尽重试后停止提交，AppGroup 缺失和服务重启也不会绕过上限；修改声明后重置计数。失败的已有 AppGroup 可通过修改声明再次调用 ZPK 更新，即使版本相同也重新应用配置，继续保留原应用、固定版本和目标 namespace；恢复提交失败仍按本轮重试预算处理。

Addon 迁移标记仅在当前 generation 尚未被观察时跳过首次更新，接管完成后的协调和重启恢复声明的 Auto/Manual/Pinned 策略。停用覆盖独立 ReplicaSet 的缩容、Pod 退出检测与原副本数恢复；Deployment 管理的 ReplicaSet 由 Deployment 控制。未显式标记归属的 HPA 按目标 API group/Kind/name 与命名空间匹配，避免误停其他同名工作负载的扩缩容。

2026-12-03：Addon 按 namespace + 实际应用名管理，允许 UI 已有应用和多声明共享目标；移除 owner 写入、校验及归属阻塞。安装提交后保存 status.appGroup，停启恢复使用应用级标记；迁移脚本保留现有 AppGroup，不再转移归属。


### dev-v1-token 的 Addon 迁移

Install/BootstrapInstall 统一使用 dev-v1 的 `common/service/k8s/addon/install`。应用和批处理任务统一使用 `w7panel.com` 下的 AppGroup；升级编排在面板资源迁移后调用 `migrate-addon-crds.sh --apply`，通过 `appgroups.w7panel.com` 接管已有应用，独立执行 `--cleanup` 退役旧安装 CRD。详见 [安装与迁移合并说明](docs/zpk-install-crd.md#2026-12-04-dev-v1-token-合并说明)。

## 用户格式与迁移（2026-12-07）

User CRD 的基础字段收敛到 `spec.base`，Passport 身份与授权归 `spec.cloud`，OIDC 绑定归 `spec.oidc`。独立用户 ID 使用 metadata 注解 `w7panel.com/userid`；业务命名空间使用 `metadata.annotations["w7panel.com/namespace"]`。旧用户名称和资源空间保留，新用户 namespace 默认等于资源名。密码登录支持 nickname/phone，歧义标识拒绝认证。

升级先导入 `kodata/crds/w7panel.com_users.yaml`，再用 `LOCAL_MOCK=true ./w7panel user-upgrade --dry-run` 预览、`LOCAL_MOCK=true ./w7panel user-upgrade` 执行；沿用既有 KUBECONFIG 配置。正式执行先将旧 User 完整备份到 `runtime/user-migration/users-*.json`（0600），可使用 `--backup-dir` 指定目录。迁移可重跑，不更名、不搬迁 Namespace 或工作负载；读取兼容旧 cloud/console 字段，写入使用新字段。迁移后回滚旧服务前应先恢复对应备份，否则旧服务无法读取新密码字段。

OIDC `/panel-api/v1/oidc/userinfo` 返回 `namespace` 自定义字段（共享用户声明也用于 ID Token），优先读取 User.metadata.annotations["w7panel.com/namespace"]，旧用户沿用原 K3k namespace；无需新增 scope。

OIDC 登录回调统一使用子面板创始人委托条件复用账号、跳过资料同步；其他身份正常同步。未开放注册返回 403，配置读取及用户查询/创建/同步故障返回 500，服务日志记录内部原因。

User 不注册专用 admission；同名 namespace 与随机 userid 在面板注册服务中处理，旧用户通过 user-upgrade 显式迁移并保留原 namespace。

UserSpec 与 CRD Schema 不定义 namespace 字段；业务空间仅存 metadata.annotations["w7panel.com/namespace"]，不兼容此前未部署的 spec.namespace。

用户基础资料使用 spec.base.login（nickname、phone）和 spec.base.info（avatar），密码哈希保留 base.passwordHash。新注解与登录 labels 统一 w7panel.com/ 前缀；注册、修改资料、user-upgrade 同步登录索引，登录使用 labelSelector 查询后核对原值，未索引旧用户兼容读取。中文/超长标识使用稳定摘要索引。

### 制品安装任务

面板从 `platform.container.shells` 生成脚本 Job，保留分组、任务来源、应用名和 `searchJob` 标签。升级时 `migrate-appgroup-metadata.sh --all --apply` 先按旧标签补齐应用脚本 Job 的 `w7panel.com/job-source` 和 `w7panel.com/group-name`，再清理 AppGroup 和面板生成的 Deployment、MicroApp 上的 `w7panel.com/shells`。可用 `sh kodata/shell/migrate-appgroup-metadata.sh --job-labels` 和 `sh kodata/shell/migrate-appgroup-metadata.sh --remove-shells` 分别预览。

ZPK 将本轮执行 ID 写入 AppGroup 的 `status.install.id`，将主安装 Job 的名称和实际命名空间写入 `status.install.job`。Job 监听更新 `status.install.phase`，Job 清理后保留已确认的结果。Manifest 转 Chart 的安装和升级由 Helm SDK 回写结果，省略 Job 引用。两条路径都只在成功时更新 `status.install.version`。运行资源的就绪变化独立记录在 `status.runtime`，停用、恢复按运行资源和归属标记查找工作负载。

### 安装表单提交到 Addon

`PUT /zpk/install` 只保存 `addon.w7panel.com/v1alpha1 Install`，返回 `groupName`、`namespace`、`installationName`；安装执行统一由已有 Addon 控制器调用 ZPK。User 引用保存经过认证的用户名称和 UID，私有制品与控制台凭据通过同空间、由 Install 拥有的 Secret 引用传递，不持久化浏览器面板 token。首次提交需要凭据时用 `migration-hold` 暂停处理。重复提交和卸载核对声明回执的组名和空间。卸载按 `status.runtime.items` 中的名称清理同空间工作负载。Service 和 MicroApp 按完整分组标签单独清理。

主安装 Job 固定运行在 `default`，使用面板安装 ServiceAccount；目标 namespace 决定 Helm release 的安装位置和集群级 AppGroup 的归属标签。应用自带的生命周期脚本维持原有运行位置。部署详情仍来自 AppGroup.status.install.job，不向 Install 写入 Job。卸载入口根据 AppGroup 来源引用删除 Install / BootstrapInstall，由 Addon 清理 AppGroup；本地应用直接删除 AppGroup。

配置摘要、HPA 和独立 Pod 快照保存在 Install 或 BootstrapInstall 的 status。工作负载使用 `addon.w7panel.com/resume` 保存原字段和停用来源。恢复遇到归属变化时保留摘要并重试。AppGroup 保留 `w7panel.com/addon-record`，调度器写回副本前核对已启用应用的旧版副本快照。首次通过面板保存带凭据的 Install 时复用 `addon.w7panel.com/migration-hold`，写入凭据引用时同步解除等待。普通更新不设置冻结标记，带 `addon.w7panel.com/migrated-from` 的迁移冻结由迁移流程解除。

### ZPK 运行账号保护

生成型 ZPK Chart 为开启集群特权的应用交付独立的 ValidatingAdmissionPolicy 和 Binding。Kubernetes 1.30+ 直接校验运行账号，无需面板回调。面板不改写安装包，也不迁移历史账号。详见主项目 `docs/src/development/zpk/index.md`。

Install 和 BootstrapInstall 忽略纯状态事件，Auto 跟踪空版本或 latest 的就绪记录每 30 分钟检查一次。

### AppGroup 资源管理与任务调度

资源收集、调度和配额校验统一放在 `common/service/k8s/appgroup`。`appgroup.SetupScheduler` 注册调度控制器，Webhook 直接复用同一包的校验逻辑。运行 `LOCAL_MOCK=true make test TEST_PACKAGES="./common/service/k8s/appgroup ./common/service/k8s/webhook"` 验证归组和准入。

AppGroup 负责资源关联、准入、排队和生命周期。`status.scheduling.items` 保存期望副本数、已准入副本数和各资源状态，`status.scheduling.resources` 汇总已分配、剩余和待准入资源。调度器从 Deployment、StatefulSet、DaemonSet 和 Job 的当前 Pod 模板读取单副本资源量，每轮只在内存中计算，AppGroup 的状态不保存模板或单副本资源明细。申请 3 个副本、获批 2 个时，对应条目的 `desiredReplicas` 为 3、`admittedReplicas` 为 2，待准入量只包含剩余 1 个副本的增量。

`PATCH /panel-api/v1/namespaces/{namespace}/workloads/{kind}/{name}/pod-resources` 通过 `appgroup.AdjustPodResources` 接收单副本目标。按调用者权限检查应用组与工作负载身份，先合并 `spec.scheduling.resourceOverrides[namespace/Kind/name]`，再更新工作负载。明确拒绝时按 UID 和已写入的记录尝试恢复。Webhook 对 Deployment、StatefulSet、DaemonSet 在准入和预留前恢复指定 Pod 字段，空字符串表示清空。未记录字段沿用新模板，不改 Helm 包和组配额。先应用 AppGroup CRD，再更新服务和 Webhook，最后切换前端。

调度器核对控制器 UID 和已生效副本数，按已准入副本数计算占用，按卷合并系统盘，再用剩余额度做增量准入。调度条目发生变化时先持久化 AppGroup，下一轮重新核对通过后才调整副本数或恢复 Job。启用排队后，Webhook 仅允许同名同 UID、状态为 `Admitted`、无暂停意图且期望和获批副本数均匹配当前并行数的 Job 恢复。

面板不再安装或访问独立的 `workloads.w7panel.com` CRD。升级不迁移或自动删除存量对象。原先读取聚合记录的调用方可从 `AppGroup.status.scheduling` 获取准入结果和资源汇总，需要模板时按所属空间、类型、名称和 UID 核对实际控制器。

同一空间内组名唯一。`apps` 和 `batch` 用于区分创建时的展示列表，两类组均支持服务、任务和混合资源。安装或升级制品保留原有调度配置及分类。应用收集沿用标签与 Helm 归属，也能识别显式绑定。Webhook 和调度器优先读 `metadata.annotations["w7panel.com/group-name"]`。Deployment、StatefulSet 和 DaemonSet 未显式绑定且未跳过调度时，按顶层 `w7panel.com/group-name` 标签、同空间 Helm 发布名和模板依次匹配。自动关联的组尚未创建时允许先创建应用。独立 Pod、Job 和 CronJob 不凭标签调度。创建、扩容和用量统计按真实控制器归属处理，详见主项目 `docs/src/development/api/addon.md`。

应用事件入口见 `appgroup/controller.go`，归属收集见 `appgroup/resource_tracker.go`。调度流程和配额计算分别在 `appgroup/scheduler.go` 和 `appgroup/resources.go`，卸载清理集中在 `appgroup/uninstall.go`。Webhook 通用校验见 `webhook/appgroup.go`，资源归属、应用准入和扩缩容见 `webhook/appgroup_apps.go`。任务处理分别位于 `webhook/appgroup_job.go` 和 `appgroup/appgroup_job.go`，按并行数向同一组申请配额。亲和性由创建方写入模板。制品生成端在主安装、升级、生命周期 Hook 和安装时的构建 Job 及 Pod 模板上写入 `w7panel.com/skip-appgroup-scheduling: "true"`，移除显式分组注解，跳过按发布名归组。

命名空间级 Install 和集群级 BootstrapInstall 共用 `spec.scheduling.resourceLimits.resources`。Seller 交付通过 Install 提供生效的 CPU、内存、GPU 和双向带宽总额。安装执行器在部署前合并到根 AppGroup 的 `spec.scheduling.resourceLimits`，显式零值移除该项。已就绪应用仅改变配额时，控制器核对来源记录与 UID，直接更新组配额。涉及版本或启动参数的变更仍走部署流程。普通安装默认不生成组上限。无安装声明时可直接编辑 AppGroup 的总额和启用项。删除调度配置后自动放行排队中的申请。升级时先更新 Install 和 BootstrapInstall CRD，详见主项目 `docs/src/development/api/addon.md`。

停用按应用所在空间和资源归属处理，排除交付到其他空间的同名安装任务。调度器识别工作负载的恢复快照，启用后保留目标副本数和手动暂停状态，按当前额度放行。仅更新调度结果时跳过应用扫描。安装完成通知由 AppGroup 事件处理并保存回执。资源更新只处理当前对象。应用控制器统一清理应用和显式关联资源，再移除 `w7panel.com/finalizer`。清理失败或子组尚未删除时持续退避重试，普通事件最多重试 3 次。父组成功移除应用清理标记后才发送卸载通知。

首次引入调度能力时，升级脚本按需创建默认空间的 `image-build`。初始化完成后不会重建用户已关闭的队列。关闭前由 Webhook 查询关联资源，控制器等待并发创建的资源清理完成。

构建组模板带有 `w7panel.com/core-app` 和 `w7panel.com/deny-delete` 标签，值均为字符串 `"true"`。升级脚本按空间、对象名、标识及调度配置核对存量组，携带资源版本补标。成功后在 AppGroup CRD 上记录 `w7panel.com/build-group-labels-migrated=true`。这两个标签供计划任务页面使用，镜像管理关闭队列仍由 Webhook 实时检查关联资源。

Webhook 通过 APIReader 查询当前组和扩缩容父对象。普通申请无论是否排队都检查勾选的配额。关闭排队时新建或恢复 Job 必须一次获得全部额度，额度不足则拒绝本次请求，原先等待的 Job 仍按配额放行。运行中的 Job 增加并行数只预留差额，申请失败则保留旧并行数。普通 Deployment 和 StatefulSet 逐副本申请，Job 按最新并行数整批申请。超额时保留已运行的 Job 和服务副本，允许主动缩容。手动暂停释放名额，恢复时重新准入。同名任务只读取匹配当前 UID 的调度记录。

调整需要申请额度的模板时先核对已准入副本的增量，Pod 不能超出父模板声明。`appgroup/template_reservation.go` 通过组版本和 UID 预留增量，调度重算确认后合并到占用量。未落库的预留在 60 秒到期后由调度器收回。扩缩容时核对 UID 和版本。规格增长和 Job 预留按当前上限、已分配声明、原规格和在途预留计算。

`GET /panel-api/v1/namespaces/{namespace}/appgroups/{group}/usage` 按调用者权限读取组内运行中 Pod，每个节点用同一次 Kubelet `stats/summary` 读取 CPU、内存、网络和卷用量。优先使用 Pod 级 `cpu.usageNanoCores` 与 `memory.workingSetBytes`，缺失时按空间查询一次 PodMetrics 补齐。同一面板登录会话及生效权限下按节点或空间合并进行中的请求，每次访问集群仍使用调用者的有效凭据。缺少 `get nodes/proxy` 权限时，仍可从 Metrics Server 读取 CPU 和内存。

系统盘配额、已分配量、剩余量、排队增量和实际用量统一使用 `rootfs-disk-size`。容器的 `ephemeral-storage` 保留原生临时存储含义。实测按 `sysbox/rootfs-rw-layer` 中的 `volumeName` 和 `path` 定位 PVC 子目录。按卷去重相同和嵌套目录，合计实际占用字节，通过 `rootfs-disk-size` 返回。统计对象是 PVC 上的真实目录。若只统计 OverlayFS 可写层，`path` 需指向该卷内的 `upperdir`。任一目录缺测时省略该字段。仅同卷系统层均未提供 `path` 的旧配置沿用整卷 Summary、local-path 目录或 CSI 卷指标，Longhorn 的 `longhorn-actual-size` 只作独立参考。

目录统计先按当前账号权限核对 PVC、PV 绑定和节点，在同节点 Agent 执行内嵌的 `system_disk.pl`，路径为独立参数。支持标准 local-path、kubelet 默认挂载路径下的 CSI 和原生 NFS。Agent 需要 `/usr/bin/perl`、`Fcntl`、GNU `du`、`timeout` 和宿主机根目录挂载，CSI 与 NFS 还需要 `hostPID`。逐段拒绝符号链接和挂载跳转，固定已打开的目录后执行 `du -sxc -B1`。需要调用者的 Agent `pods/exec` 权限，禁止为读取指标扩大权限。每节点同时至多一次扫描，按卷和目录集合隔离缓存，成功缓存 60 秒，失败冷却 10 秒。系统盘补采合计最多等 8 秒，预留 500 毫秒响应。PVC、PV 和 CSI 查询合计仍限 2 秒。

带宽用每个 Pod 两次默认网卡计数的增量和实际时间差计算，按 bit/s 汇总为 `ingress-bandwidth`（下行）和 `egress-bandwidth`（上行）。优先通过 `metrics.Query` 从 VictoriaMetrics 读取本组 Pod 最近 150 秒的原始收发计数，按 UID、节点和网络沙箱核对末两个点，采样间隔最多 75 秒。与 Summary 并行共用 2 秒预算，首次打开即可使用已有样本。仅缺数据的 Pod 双向回退到本地采样。进程内按面板登录会话、生效权限、节点和 Pod UID 保留本地原始样本 20 秒，不缓存接口结果。临时 Kubernetes 凭据轮换不会重置样本。Summary 报错时，只对仍缺少有效带宽的故障节点补查 `metrics/cadvisor`，从网络沙箱的 `eth0` 收发计数计算带宽。401、403、429、主机网络以及成功响应缺字段时跳过兜底。每个进程按会话、权限和节点合并并发采集，成功和失败均限频 10 秒，最多保留 128 份节点网络样本。本地采样来源或网络沙箱变化后重建基线。回退后仍缺读数或使用主机网络时省略双向带宽。读取和调度均不写入实测值。保留 `status.scheduling.resources.used` 的字段定义，历史值不影响状态比较，下次正常更新调度状态时移除。

同卷系统盘按最大容量计入，待准入只算差额。独立盘按控制器分别比较模板总量和活跃 Pod 总量，取较大值后累加。存量带宽或系统盘格式错误时记录对象和字段。无法计量已有受限用量时，调度状态为 `InvalidResources`，暂停新增准入并允许缩容和修正。

DaemonSet 按节点申请名额。受限组创建或恢复 DaemonSet 时，Webhook 将必需节点亲和性整体替换为 `nodeSelectorTerms: [{}]`。这个空分支不匹配任何节点，无须预留节点标签。顶层注解 `w7panel.com/daemon-admission` 保存原始必需条件和已生效的节点名单，节点选择器、偏好条件和 Pod 亲和性保持不变。排队中修改业务模板保留等待条件，运行中修改沿用已生效的节点名单。调度器确认 AppGroup 准入结果后单独更新准入条件。等待时目标节点数为 0 也不视为主动停用，整组就绪判定仍需等待。有名额时，`appgroup/daemon_admission.go` 把原节点亲和性与获批节点名取交集，避免控制器反复请求未批准的节点。保留未退出 Pod 的名额，节点集合改变前回源核对。仅调整名额且现有滚动更新已完成时暂用 OnDelete，下次修改业务模板或解除配额时恢复原策略。停用快照只保存业务亲和性。重算时过滤节点心跳和不影响调度的更新，集合不变不写模板。解除配额或删除独立组保留 Helm 服务时，恢复原始必需条件并移除快照。Pod 创建时仍核对控制器 UID、节点和名额。隔离控制器回归见上级目录 `tests/test_daemonset_admission.sh`。

受管 Pod 通过工作负载 UID 和控制器链确认归属。删除独立组时保留仅按顶层标签关联的应用，准入写入的模板注解不扩大清理范围。CronJob 自动归组传递发布身份。删除分组时，子 Job 按自身归属处理。显式绑定的子 Job 随组清理，不能借父 CronJob 的 Helm 身份恢复或补建 Pod。删除独立分组时清理仅在模板显式绑定的服务，保留仅按 Helm 发布关联的服务和任务，按最新目标恢复因配额等待的资源。手动暂停、停用和应用卸载不触发恢复。

所有归组工作负载按勾选项检查 CPU、内存与各方向带宽。完全未声明或只填写 requests 同样拒绝启动。只限制并发数的组按名额调度。AppGroup 仅恢复明确保存的单副本字段，不按组总额生成资源上限。

CPU 和内存分别优先读取 Pod 模板 `spec.resources.limits` 里的正数上限，整个 Pod 只计一份。没有 Pod 上限的受限维度要求普通容器和初始化容器逐一声明正数 limits。新版制品以 Kubernetes 1.34 的 PodLevelResources 为前提。组限制带宽时，Pod 模板必须按方向填写正数 `kubernetes.io/ingress-bandwidth`（下行）或 `kubernetes.io/egress-bandwidth`（上行）。GPU、系统盘按需申请。Webhook 与调度器共用必填检查。挂起或零副本时可以先保存，实际启动、扩容或恢复时缺项会被拒绝，已在队列中的申请缺少新增必填项时继续等待。计算资源按已准入副本数乘单副本声明，缩容释放对应计算额度。调度器和 Webhook 不查询 PodMetrics。稳定和纯排队组由事件唤醒，未落地的预留在最早到期时重新结算。只有受限且包含 DaemonSet 的组才需要读取节点列表。

Pod 创建时，`webhook/pod.go` 读取真实控制器、调度记录和所选 Pod，核对 UID、名额与目标节点。受限组的滚动更新禁止额外副本，单副本服务可能短暂中断。新旧 ReplicaSet 共享 Deployment 名额。节点停止调度后，仍在运行的 DaemonSet Pod 继续占用名额。旧 Helm Pod 退出时通过本地 UID 索引找到关联组，触发系统盘和节点名额回收。Kubernetes 1.34 的 GPU 上限写在容器上，按 Pod 汇总再乘副本数。无限额时只按资源事件维护关联与模板分配量，不定时重算，不统计 Pod。

### AppGroup 集群作用域

面板以 AppGroup 的 `metadata.name` 作为 `groupName`。站点注册直接按 `spec.target.name` 写入 AppGroup 凭据，并核对目标空间。顶部菜单只在 default 为共享 MicroApp 添加 `-root` 别名。升级、卸载检查、资源跟踪、依赖、环境和静态资源均使用该值。Service 和 MicroApp 按完整的 `w7panel.com/group-name` 查询，具体对象按其真实名称和空间访问。default 的 Service 列表只为缺少该标签的服务保留旧 `group` 标签查询。服务与菜单不从发布名、清单、实例标签或同名资源推断分组。表单保存端口时按工作负载 UID 管理面板 Service。工作负载附属服务 `-lb`、`-headless` 仅在分组标签一致时同步，跳过 Helm 和其他控制器管理的对象，删除时校验 UID。

AppGroup 按 `w7panel.com/namespace` 过滤，默认空间的对象名为原名，其他空间使用 `<namespace>.<name>`。Install 和 BootstrapInstall 在 `status.appGroup` 分别返回归属空间 `namespace`、对象名 `name` 和实际发布名 `releaseName`。跨空间 Helm 采集使用 release 的两个归属注解。新版 Chart 和镜像配合使用。升级 Job 在导入 CRD 前运行 `kodata/shell/migrate-group-scope.sh`，等待旧 Pod 退出，校验 Secret 备份后重建旧 CRD 并恢复数据。Deployment 通过 `start-panel.sh` 选择启动命令。迁移时独立的 `server:group-transition` 关闭两类控制器，沿用面板 HTTP；迁移准入由当前启用的面板或 Agent Webhook 处理。脚本确认迁移完成后滚动切回 `server:start`。中断后按检查点继续，恢复失败时尝试回滚数据，镜像版本保持不变。详见主项目 `docs/src/development/api/addon.md`。

### 计划任务分组

AppGroup 准入对 `spec.scheduling.resourceLimits.coveredResources` 内的 `pods` 校验正整数，未启用的历史值不参与校验。组带宽配额与每个任务的 Pod 带宽分别声明。组限制带宽时，启动任务须在 Pod 模板注解填写受限方向的 `kubernetes.io/egress-bandwidth` 或 `kubernetes.io/ingress-bandwidth`。回归命令为 `LOCAL_MOCK=true make test TEST_PACKAGES='./common/service/k8s/appgroup ./common/service/k8s/webhook'`。

计划任务页面只展示当前空间的 batch 类型 AppGroup，包括空组。前端读取同空间的 Job、CronJob 进行计数，周期任务的执行实例只进入执行记录。无需扩展 AppGroup 状态或注册任务统计控制器。

主、子面板升级 Job 在 `migrate-appgroup-layout.sh` 完成字段转换后调用 `migrate-panel-tasks.sh`。Shell 通过 kubectl 和 jq 检查旧版面板独立任务，按需创建同空间的普通批处理组 `default-jobs`，带资源版本原地补归属。共享 Webhook 仅在 `tasks` 阶段、升级账号和 Pod UID 均匹配时放行任务更新；其他请求仍走正常准入。

冲突时重试升级，已归组任务会跳过。成功后升级脚本为 AppGroup CRD 写入 `w7panel.com/panel-tasks-migrated=true` 注解。删除分组后不自动重建。用隔离的 KUBECONFIG 运行 `LOCAL_MOCK=true make test TEST_PACKAGES='-run "Test(TaskMigrationAdmission|MigrationAdmission|ExistingJobCannotChangeAppGroup)" ./common/service/k8s/webhook'`，并运行 `sh kodata/shell/migrate-panel-tasks_test.sh` 和 `sh kodata/shell/migrate-appgroup-layout_test.sh`。

### AppGroup 字段与升级

展示信息写入必填的 `spec.info`，原始制品信息保留在 `spec.addon`。安装目标使用 `spec.install.version`，部署成功后更新 `status.install.version`。批处理策略与结果分别使用 `spec.scheduling` 和 `status.scheduling`。控制器只处理新字段。

升级旧集群时使用配套 Chart 和镜像。主、子面板升级 Job 共用无参数入口 `migrate-appgroup-layout.sh`。该脚本先处理作用域，再调用 `migrate-legacy-crds.sh` 导入历史对象，随后转换字段。没有旧安装记录、冻结的迁移记录或恢复计划时，Addon 迁移跳过 AppGroup 列表查询。已有最终结构且旧 API 导入完成时跳过过渡 CRD 和对象扫描。迁移中断时保留过渡 CRD，重试只转换剩余对象，构建组初始化成功后再安装最终 CRD。提前覆盖最终 CRD 可能裁剪旧字段。旧版部署失败、进行中或状态未知时，若目标与原版本相同，迁移只保留目标，不推断已安装版本。

作用域迁移会保留仅由面板 finalizer 阻塞的 AppGroup 卸载请求。脚本校验备份后重建对象，再按新 UID 和资源版本恢复删除状态，正式控制器启动后继续清理。若仍有 MicroApp 引用、未知 finalizer 或与旧 UID 绑定的 CRD 清理授权，请先核对升级日志并在旧版本完成卸载。不要直接清空 finalizer。
