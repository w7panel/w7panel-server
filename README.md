# W7Panel 后端

基于 Go + Gin 的 Kubernetes 云原生应用管理平台后端服务。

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

Pod 模板添加 `w7.cc/inject-root-ca: "true"` 注解后，Admission Webhook 会将集群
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
w7panel 镜像，也可通过 `w7.cc/root-ca-bundle-image` Pod annotation 指定镜像。该镜像必须包含
`/bin/sh`、`cat`、`chmod` 和 `/etc/ssl/certs/ca-certificates.crt`。JVM 使用独立的 JKS/PKCS12 truststore，不属于此 PEM
环境变量注入范围，需要应用镜像预装 truststore 或单独注入
`JAVA_TOOL_OPTIONS`。

## 主要功能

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
- **制品静态状态** - 静态状态接口同时返回回源根地址和完整 `respoUrl`，完整地址保留订单查询参数供制品授权检查使用
- **应用资源跟踪** - AppGroup Controller 自动为已归组的 workload 补齐 `w7.cc/group-name`，由 informer 持续同步 Deployment、StatefulSet、DaemonSet 等资源状态
- **应用依赖关系** - AppGroup 通过 `spec.dependencies` 保存具体依赖实例；MicroApp Controller 根据每个 MicroApp 的 `w7.cc/group-name`，将所属 AppGroup 的依赖重建为 `w7.cc/depends-<releaseName>`，供面板直接反查关联入口和应用摘要
- **应用类型索引** - ZPK 与 Helm 创建 AppGroup 时同时初始化 annotation 和 label `w7.cc/manifest-type`；WorkloadManager 在纳入正常协调的启动初始事件及后续事件中，从非空 annotation 幂等回填历史 AppGroup 缺失的 label，支持 Kubernetes 标签选择器直接筛选应用类型
- **应用动态值来源** - `/panel-api/v1/zpk/config?runtimeContext=true&releaseName=<appgroup>` 根据已安装 AppGroup 的 `spec.zpkUrl` 请求并透传 ZPK 动态值，不依赖目标应用是否创建 MicroApp，也不生成安装配置
- **集群管理** - 节点、资源对象管理
- **网关插件权限** - 为创始人默认权限注册网关插件查看、新建、编辑和删除菜单权限
- **插件微应用入口过滤** - 顶部微应用接口根据 MicroApp 的 `w7.cc/manifest-type=gateway-plugin` 注解排除插件，避免出现在顶部菜单和“应用直达”列表
- **顶部微应用角色判定** - 顶部入口只统计 `founder`、`super`、`normal` 面板角色对应的 Binding，功能菜单分组不参与多角色判定

### BootstrapInstall 预装制品

控制器在 `k8s.watch=true` 时随共享 Controller Manager 启动。每个 BootstrapInstall 直接声明制品、目标和执行策略，不再依赖 BootstrapProfile。只有对应 AppGroup 同时满足 `status.ready=true` 和 `status.deployStatus=deployed` 时任务才进入 Ready；安装 Lease 会持有到真实部署完成、失败或超时。CRD 清单位于 `kodata/crds/addon.w7panel.com_bootstrapinstalls.yaml`，详细设计见 [BootstrapInstall 预装制品方案](../docs/src/development/bootstrap-installation.md)。

`spec.strategy.maxRetries` 未填写时默认重试 3 次；显式设置为 `0` 时不重试。由 Bootstrap 创建的 AppGroup 部署失败或超时时，Controller 会先请求删除失败实例，待 AppGroup 标准卸载流程完成后重新安装；非 Bootstrap 所有的同名 AppGroup 不会被自动删除。

当前自动安装执行器仅支持 HTTPS ZPK 源。`type` 未填写时默认为 `ZPK`，其他类型会被 Installation 校验拒绝。ZPK 可通过 `installOptions.helmValues` 提供安装参数。Controller 在 BootstrapInstall 被协调且 AppGroup Ready 时检查版本：固定 `artifact.version` 会先与 AppGroup 已安装版本进行本地比较，相同则不请求 ZPK；不一致以及版本留空或为 `latest` 时，才通过 ZPK 制品信息接口查询可用版本。请求使用有效的 `is_upgrade` 和 `cur_version` 参数，不再发送已废弃且服务端未使用的 `check_upgrade`。没有更新后不会安排定期检查，检测失败会在 1 分钟后重试。空版本或 `latest` 仅自动升级到更高版本，固定版本在不一致时收敛到该版本，也可用于回退。不需要 `revision` 手动触发。更新仅允许操作 `w7.cc/bootstrap-owner` 精确匹配当前 Installation UID 的 AppGroup，非 Bootstrap 管理的同名应用不会被更新。删除 BootstrapInstall 只会卸载当前 Installation 所有的 AppGroup，再由 AppGroup Controller 完成 Helm 卸载；不兼容旧 BootstrapProfile 所有权格式。内置允许 `zpk.w7.cc` 和 `zpk.fan.b2.sz.w7.com`，其他 HTTPS 主机需显式配置：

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

`installOptions.children` 可使用与 Install CRD 相同的子应用参数。设置 `spec.disabled: true` 会缩停应用工作负载；恢复为 `false` 后重新应用制品。旧制品安装资源在升级脚本中先迁移归属，再清理旧 CRD。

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
kubectl get bootstrapinstall
```

BootstrapInstall 的创建、spec 变更或 Controller 启动扫描会触发版本检查，Ready 后不做周期轮询。内置声明通过 `w7.cc/bootstrap-builtin=true` 标签限定清理范围；升级脚本会删除带该标签但已不在清单中的 Installation，用户自建声明不受影响。更新失败沿用 `maxRetries`；达到上限后停止主动协调，冷却 10 分钟后可由下一次外部协调事件重新尝试。

## API 接口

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
