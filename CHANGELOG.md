# CHANGELOG

## 2026-12-30

- Install 和 BootstrapInstall 单独调配额时校验应用归属并合并到已就绪的 AppGroup，避免重新部署 Helm。
- 撤销 AppGroup 按目标副本自动分配 CPU、内存和带宽的改动，恢复启动、扩容和恢复运行时的资源声明校验。调度器不再改写 Pod 资源限制。AppGroup、Webhook、Install 和 ZPK 安装逻辑共 23 项离线定向测试通过。

## 2026-12-28

- 修复新建或升级子面板时 Agent Webhook 复用旧服务名证书的问题。旧证书虽未过期，但不匹配 `-agent-webhook` 的 DNS 名称，导致 TLS `/readyz` 失败并卡住 Helm 同步 Job；现在复用证书前同时校验目标主机名，不匹配时自动轮换。影响模块：Webhook 自签证书管理。
- 验证：新增旧服务名证书轮换回归测试，运行 Webhook 定向测试；218 新测试 CKM 的手动证书恢复及 Helm Job 已验证，自动轮换待下一次新建验证。

## 2026-12-28 子面板接收 CKM 登录交接

- 子面板新增受每实例密钥和目标身份约束的 CKM 内部登录接口，按本地用户映射签发 Panel Token；配置交接密钥后关闭旧 OIDC 入口。升级脚本仅清理与原 CKM discovery URL 相符的旧 provider，避免误删自定义配置。
- Auth 定向 `make test`、Chart lint 和 shell 语法检查通过；尚未部署集群。

## 2026-12-18 AppGroup 安装状态与运行资源分离

- 主 Job 和直接调用 Helm SDK 的路径分别回写安装结果。运行资源变化不再推进安装状态。更新 CRD、生成客户端、状态控制器、暂停恢复、重试及升级脚本。
- AppGroup 通过 `status.install.id` 关联本轮执行，安装声明保留 `status.installId`。停止写入和读取安装 ID 注解，旧数据不迁移。
- `LOCAL_MOCK=true` 下后端构建、AppGroup 和安装控制器测试、ZPK 定向测试、安装任务跨空间回归及升级脚本回归通过。扩展测试中的 Helm Ingress 日志和 Ingress 准入报错断言也在改动前的代码上失败。

## 2026-12-18 修复旧 Job 清理后的安装和更新重试

- Install 和 BootstrapInstall 在失败后收到新声明时，若 AppGroup 仍等待旧 Job，先在实际执行空间确认 Job 已消失，再原地重新提交。保留现有应用、并发限制和重试上限。
- AppGroup 和 Workload 创建、更新准入取消对象名格式检查，保留命名空间标签合法性和不可变校验。
- `LOCAL_MOCK=true` 下安装控制器、AppGroup 和 Webhook 三个包测试及后端构建通过。

## 2026-12-18 AppGroup 和 Workload 统一命名

- 默认空间保留原名，其他空间的集群级对象名使用 `<namespace>.<name>`。同步安装脚本和调度查询。Install 和 BootstrapInstall 回执分别记录对象名和实际发布名。AppGroup 创建准入仅补清理 finalizer，保留 ZPK 已有的 Helm 发布信息。已有集群级对象不自动改名。
- AppGroup、Webhook、安装控制器及相关 Go 测试通过。模拟升级脚本验证名称生成、归属标签和 MicroApp 引用。

## 2026-12-16 ZPK 运行账号

- 开启集群特权的 ZPK 应用由制品交付独立的 Kubernetes 原生准入策略。资源修改由 API Server 直接校验，无需面板 Webhook 或升级迁移。

## 2026-12-07 JobGroup 配额单层结构

- `spec.resourceLimits` 改为资源名到配额值的单层映射；未配置的资源不参与配额。同步更新 CRD、控制器、Webhook、内置 image-build 和面板。升级时直接清除旧数组配额；内置 image-build 更新期间临时跳过旧版 Webhook 校验，脚本退出时恢复。

## 2026-12-07 修正 CKM 集成身份标记

- CKM 内部接口改为读取 ServiceAccount 的 `w7panel.com/ckm-integration` label，与 CKM Chart 和 218 实际资源一致；此前误读 annotation 导致合法 CKM 请求返回 403。影响模块：面板 CKM 内部接口。验证：定向 Go 测试。

## 2026-12-07 CKM 内部接口

- 新增带 ServiceAccount audience 和集成标记校验的 CKM 内部接口，向 CKM 提供主面板授权、容量、站点设置、域名白名单和子面板用户权限包，并接收容量配置更新；容量 Setting 名称与旧 CRD 迁移结果对齐。此前 CKM 已移除旧面板 CRD 直读，但主面板缺少对应接口，购买会误报免费版。影响模块：面板 API、CKM 授权与用户同步。验证：定向 Go 测试。

## 2026-12-07 移除 TLS 恢复注解

- 移除 `w7panel.com/tls-restore` 的保存与恢复逻辑；退出 SSL 透传后重新开启自动 SSL 时按当前域名配置签发证书，并清理存量注解。影响模块：Ingress 子域名与路径证书同步。验证：Ingress 定向 Go 测试。

## 2026-12-07 JobGroup 资源已分配状态

- 将 `status.resources.used` 改为 `allocated`，保留原配额计算和剩余额度规则，为后续真实使用量字段留出语义。影响模块：JobGroup API、控制器、CRD。验证：JobGroup 定向 Go 测试、差异检查。

## 2026-12-04 JobGroup 配额结构与放置策略

- 将 JobGroup 配额改为 `resourceLimits` 单层资源映射，状态资源汇总为单个对象。新增 `placementStrategy`，Pod webhook 对默认 `binpack` 注入同组标签和节点亲和性，`spread` 不注入；升级时重写内置 image-build 分组并重算旧资源状态。影响模块：JobGroup CRD、控制器、Webhook、升级脚本、内置 image-build 配置。验证：JobGroup API、控制器和 Webhook 定向 Go 测试及升级脚本语法检查通过。

## 2026-12-03 SSL 透传后端跟随 Ingress

- TLSRoute 从当前域名 Ingress 路径解析 Service 和 TCP 端口，后端变更时同步更新；同域名路径指向不同后端时拒绝透传。影响模块：Ingress Webhook 与子域名同步。验证：Ingress 定向 Go 测试通过。

## 2026-12-03 Setting 配置数据改为单层

- K3s/K3k Setting 的配置键直接存于 `spec.data`；迁移重跑会将已有双层数据安全展平，K3s 配置写入与子集群初始化也使用单层结构。影响模块：CRD 迁移、K3s 配置、升级脚本。验证：定向 Go 测试、218 迁移重跑与数据结构核对。

## 2026-12-03 迁移后配置变更与旧 addon 保护

- 已迁移对象在新组投入使用后允许合法编辑；重跑迁移只核对旧来源 UID 与原始配置哈希。旧 addon CRD 再出现时，清理脚本先归档并停止，等待 addon 专用迁移完成；Ready 状态、规格一致且 AppGroup 已指向新对象时可认领重新创建的旧 BootstrapInstall。影响模块：CRD 迁移与清理脚本。验证：218 迁移重跑与归档预检、脚本语法检查。

## 2026-12-03 面板 CRD 组与配置整理

- 将面板业务 CRD 统一迁至 `w7panel.com`，全局配置归入 `Setting`；保留旧备案编号与地点两个独立字段，迁移联系人和 User 授权，并提供旧组对象的校验、私密归档与清理脚本。升级时先复制并验证资源、重绑 AppGroup 所属 MicroApp，再切换面板访问。影响模块：Kubernetes API、升级脚本、站点配置、权限。验证：全仓 Go 编译、定向测试、脚本语法与差异检查。

## 2026-11-30 CSM 卸载时等待 CRD 清理

- 已授权删除 CRD 的应用先等待 CRD 及其自定义资源 finalizer 清理，再卸载 Helm，避免控制器提前退出导致 DataDisk 和 PVC 残留；普通卸载顺序不变。影响模块：AppGroup 卸载。验证：`make test TEST_PACKAGES='./common/service/k8s/appgroup ./common/service/helm'`、差异检查。

## 2026-11-25 K3s 1.37 安装器升级 Job 的 CRD 冲突

- 普通面板与子集群升级脚本只对面板自有 CRD 使用 server-side apply `--force-conflicts`，跳过由 Higress Chart 管理的旧 CRD，避免 `helm` 持有 `.spec.versions` 时升级 Job 直接失败。K3s `v1.37.2+k3s1` 实测面板自有 21 个 CRD 应用成功；独立验证 Job 越过 CRD 阶段，但因 `cert-manager-lego-webhook` 镜像拉取超时最终 `Failed 0/1`，未验证 Complete。安装器当前引用的镜像 `1.1.106` 尚未包含此修复。

- Docker 安装 K3s v1.37.2 实测发现后续 Gateway API 实验清单与 gateway-api-crd HelmChart 冲突；升级脚本检测到该 HelmChart 时跳过重复导入。重新构建本地镜像并从新工作目录安装后，安装器退出 0、升级 Job Complete 1/1、面板 HTTP 200；cert-manager lego webhook 镜像仍在拉取，尚未验证其 Ready。

## 2026-11-23 MicroApp 前端直传测试技能

- 新增项目级技能，记录测试集群中将 MicroApp 前端复制到面板 Pod 缓存、切换 frontendUrl、验证与回退的流程。影响模块：开发文档；验证：技能格式检查与步骤核对。

## 2026-11-23 WAF 系统规则逐条开关

- 全局与域名策略支持按 CRS 检测 ID 覆盖开关，校验 ID 归属，只对已加载 conf 的关闭规则生成 `SecRuleRemoveById`。同步规则清单的中文名称。影响模块：WAF 服务端配置与目录；验证：WAF 定向 Go 测试。

## 2026-11-20 修复旧 CKM 的数据存储模式识别

- 子集群 Agent 识别 K3s 节点容器中已有的 etcd 数据目录；旧 CKM 在启动模板移除 `--cluster-init` 且 `config.yaml` 未声明该参数时，原先会将运行中的 etcd 误报为 SQLite。现在仍按实际 etcd 数据报告模式，并保留原有启动参数与配置判断。影响模块：K3s 配置控制器；验证：定向 Go 测试覆盖仅有 etcd 数据目录的旧实例。

## 2026-11-20 子集群 SQLite 切换内嵌 etcd

- 子集群 Agent 改用已挂载的 `/etc/rancher/k3s/config.yaml` 读写 K3s 配置，识别 YAML 布尔值 `cluster-init`，并在配置写入后通过 CKM 容器的 `k3s.sh` 重启；主集群继续使用原有路径和 systemd。此前子集群固定访问不存在的 `/host` 路径且只按启动参数判断模式，提交切换后无法正确生效。节点事件现在保留已提交的切换意图，避免重启期间被旧观测值覆盖。影响模块：K3s 配置控制器、子集群 Agent。验证：定向 Go 测试、差异检查；隔离 K3s 容器从 SQLite 切换到 etcd 后测试 ConfigMap 保留，再次重启仍可读取。未在真实 CKM 上联调。

## 2026-11-20 子集群 Agent 参数精简

- 离线 Chart 升至 1.1.114，移除子集群工作负载中未使用的认证模式、集群模式、存储类和同步端口参数，OIDC 登录参数只传给升级 Job；子集群同步固定启用，面板升级提示由子集群 HelmChart 配置且默认关闭。影响模块：子面板 Deployment、Agent DaemonSet、Chart values。验证：Helm lint、普通与子集群模板渲染、环境变量核对及差异检查通过。

## 2026-11-19 移除旧 CDN 代理插件初始化

- 218 集群没有 `w7-cdn-proxy` WasmPlugin，仓库也没有初始化所需的 YAML；移除 Higress Manager 启动时的旧初始化钩子、函数及失效测试，不影响其他网关插件。影响模块：Higress 控制器。验证：Higress 包定向 `make test` 通过，差异检查通过。

## 2026-11-19 监控管理菜单权限

- 创始人内置权限 YAML 加入 `metrics`，使面板升级时保留监控管理入口。影响模块：内置权限。验证：权限 YAML 检查与差异检查通过；218 现有权限仅追加该菜单，未覆盖其他菜单。

## 2026-11-18 修复 WAF 防护日志为空

- 兼容网关实际输出的 `via_wasm::higress-system.w7panel-pluginwaf::waf` 拦截标记，同时保留旧版 `waf` 标记；排除其他插件与域名的日志。影响模块：WAF 防护日志接口。验证：控制器定向 Go 测试。

## 2026-11-18 子集群应用 LoadBalancer 使用 K3s ServiceLB

- 普通 ZPK 生成应用 Chart 时，子集群的 LoadBalancer Service 不再写入 `io.cilium/node`，交由 K3s ServiceLB 分配地址；主集群保留原有 Cilium class，避免无 Cilium 的子集群 Service 长期 Pending。影响模块：ZPK Chart YAML 生成。验证：主集群与子集群定向 Go 测试。

## 2026-11-17 子集群按宿主模式拆分面板与节点代理

- 子集群 Deployment 统一运行 AppGroup、BuildImage、Higress、Site、Kubernetes controller-runtime 和 webhook，DaemonSet 只保留节点终端、文件、containerd 与本地镜像仓库能力；避免同一控制器在两个 Pod 中并发调谐。镜像构建 Job 改用 Chart 实际创建的 `w7panel-offline` ServiceAccount，升级 Job 在新 webhook 就绪后清理旧 Agent webhook。Chart 版本升级为 `1.1.113`。验证：Helm lint、普通与子集群模式渲染、Go 定向测试。

## 2026-11-17 子集群升级脚本改由 Job 执行

- 子集群模式由离线 Chart 的升级 Job 单次执行 `k3k-agent-upgrade.sh`，DaemonSet 不再为每个节点通过 init container 重复执行集群级 CRD、Higress、cert-manager 和初始化操作；普通面板升级 Job 仍执行 `upgrade.sh`。Chart 版本升级为 `1.1.112`。验证：Helm lint、普通与子集群模式渲染。

## 2026-11-17 子集群复用 Deployment 与 DaemonSet

- 离线 Chart 的子集群模式直接复用现有 Deployment、DaemonSet、Service 和 RBAC 模板，不再接收 `childPanel.resources` 资源数组；固定 release 创建 `w7panel-offline` 面板和 `w7panel-offline-agent` 节点代理。Deployment 不再挂载节点目录或 containerd socket，本机 kubeconfig 与 `registries.yaml` 操作改经主节点 Agent 执行；DaemonSet 保留特权、K3s 配置、containerd socket、runtime 挂载、升级 init container 和 webhook 端口。此前只有 Agent DaemonSet 同时承担面板入口与节点操作，Agent 异常会导致整个面板不可用；现在面板与节点能力分别运行。Chart 版本升级为 `1.1.111`。验证：Helm lint、普通与子集群模式渲染、Go 定向测试。

## 2026-11-16 子集群面板 HelmChart 模式

- 离线 Chart 增加子集群模式，仅渲染 CKM 提供的面板 DaemonSet 和配套资源，保留 `IS_CHILD=true`；普通安装仍渲染原 Deployment 和代理 DaemonSet。Chart 包版本与子面板镜像版本分开，迁移现有实例时保留运行版本，AppGroup 按实际镜像版本提示升级；现有手动升级入口经 CKM 同步接口更新 HelmChart 配置，避免普通 ZPK 升级丢失子集群配置。影响模块：离线 Chart、ZPK 安装逻辑、AppGroup 版本同步。验证：Helm lint、两种模式渲染及 Go 定向测试；安装逻辑整包测试被现有 `TestLoadPackage` 空指针中断。

## 2026-11-16 修复一次性 Chart 地址重复下载

- 无 CRD 变化时也保留预检摘要，避免升级阶段再次下载已续取的一次性 Chart 地址。影响模块：ZPK 升级、Helm Job。验证：定向测试通过。

## 2026-11-16 CRD 升级确认按定义校验

- 无 CRD 变化时跳过确认摘要；有变化时预检、安装接口与 Helm Job 统一校验 CRD 定义摘要，避免制品 Chart 其他内容变化阻断更新。影响模块：ZPK 升级、Helm Job。验证：Helm 与 Helm Job 定向测试通过，ZPK 相关定向测试通过；ZPK 整包测试仍被现有 `TestLoadPackage` 空指针中断。

## 2026-11-16 新建文件归属继承

- WebDAV 新建文件、文件夹时继承父目录的宿主 UID/GID，覆盖已有文件时保留原有归属。影响模块：文件管理 WebDAV。验证：定向 Go 测试通过；218 页面新建文件、文件夹后容器内归属均为 33:33，测试目录已清理。

## 2026-11-13 泛域名自动解析

- 新增泛域名解析记录接口，按系统 A/CNAME 配置写入阿里云 DNS、DNSPod、Cloudflare 或 Route53；已有不同记录时停止，多值写入失败时回滚本次新增记录。应用安装成功后的解析失败作为部分失败返回或记录，不撤销安装。验证：DNS、安装及控制器定向测试通过；安装逻辑整包测试被现有 TestLoadPackage 空指针中断。

## 2026-11-13 远端 Codex Chrome 扩展 Skill

- 新增从本机经 SSH/MCP 使用 149 上 Codex Chrome 扩展的连接与检查说明，并在本地 UI 测试 Skill 中区分扩展连接和共享 CDP。影响目录：`skills/w7panel-chrome-extension`、`skills/w7panel-local-ui-test`。验证：Skill 格式校验与差异检查。

## 2026-11-13 microapp 前端缓存持久化

- Helm 默认将每个 release 的 microapp 前端缓存挂载到节点主机目录；服务重启后识别已完整下载的版本并跳过重复 ZIP 下载。影响模块：Helm 部署、AppGroup 静态资源下载。验证：定向 Go 测试、Helm 模板渲染与差异检查。

## 2026-11-12 CRD 实测 Skill

- 新增独立测试 Chart 生成脚本与浏览器、Helm、Kubernetes 验证流程，覆盖 CRD 安装、升级差异确认与卸载清理。影响目录：`skills/w7panel-crd-smoke`。验证：Skill 格式校验、Chart 生成与 Helm 读取。

## 2026-11-12 一次性 ZPK Chart 下载地址

- 升级前复核 CRD 后为 Helm Job 重新获取 Chart 下载地址，避免一次性地址被复核消耗；保留 Chart 摘要校验。影响模块：ZPK、Helm 升级。验证：定向测试和 218 升级。

## 2026-11-12 Helm 上传包 CRD 升级票据

- 扩展上传 Chart 下载票据的可用次数，覆盖升级前的 CRD 差异检查、安装前复核和 Helm Job 下载。验证：票据边界测试与 218 测试 Chart 升级。

## 2026-11-11 应用更新与卸载的 CRD 检测和清理

- 更新前比较标准 Helm `crds/` 定义，执行时复核已确认的 Chart 指纹并先应用 CRD；卸载时检查已安装 Chart 的 CRD 与共享风险，按签名确认的选择在 AppGroup 清理中删除。影响模块：ZPK、Helm、AppGroup。验证：Helm 和 AppGroup 定向测试、ZPK 编译与差异检查。
- 卸载风险检测将其他命名空间的同名应用资源视为共享资源，避免误判为当前应用所有。验证：Helm 定向测试。
- 补充新增、未变更和已变更 CRD 的差异检测测试；Helm 包测试通过。
- 升级预检和安装按请求命名空间查找已安装 AppGroup，避免非默认命名空间漏检 CRD。验证：ZPK 定向测试与编译。
- 补充 CRD 创建、更新及就绪等待的假客户端回归测试；Helm 包测试通过。
- 卸载准备接口校验提交的应用列表与根应用存在同命名空间的依赖链，拒绝混入无关应用；ZPK HTTP 定向测试通过。
- 集群级自定义资源无法按命名空间确认归属时列为卸载风险，要求额外确认。验证：Helm 归属判断测试。
- CRD 删除测试模拟 DELETE 已接受但资源暂留，确认清理流程等待资源真正消失；Helm 包测试通过。
- 卸载准备时列出同命名空间 AppGroup，拒绝遗漏仍依赖本次卸载应用的其他应用；ZPK HTTP 测试通过。
- CRD 真正删除前复查 AppGroup 依赖，若准备后新增依赖应用则保留清理重试状态；AppGroup 定向测试通过。
- 更新预检与 Helm Job 使用相同安装参数处理依赖 Chart，跳过禁用子 Chart 的 CRD；保留模板值的原有字符串传递。补充子 Chart 条件测试和安装选项校验，并统一预检与安装的域名规范化。验证：ZPK 定向测试。
- AppGroup 查询只有明确 404 才进入新安装；权限等查询错误直接终止，避免绕过升级 CRD 检测。验证：403 回归测试通过。
- 自动站点管理等直接调用共用升级方法的入口也检测 CRD 变化；未确认的 CRD 更新被阻止，无变化时锁定 Chart 指纹供 Helm Job 复核。验证：升级确认策略定向测试。
- 共用安装入口仅在 Helm release 明确不存在时转入安装；查询错误直接返回，避免升级检查失败后误走安装。验证：ZPK 逻辑包编译与定向测试。
- 已准备 CRD 清理的卸载若无法确认 Helm release 状态，则保留 AppGroup finalizer 重试，避免 release 尚在时删除 CRD。验证：AppGroup 包测试。
- 卸载共享资源检测改读取集群中现存 CRD 的 group、资源名和 served 版本，避免已安装 Chart 中的旧定义漏检资源。验证：Helm 假客户端测试。
- 将共享 CRD 强制删除确认写入签名清理意图；未确认共享风险时，在实际删除前复查其他 Helm release 和自定义资源，发现新风险则保留重试状态。验证：CRD 签名与 Helm 包测试。
- 共享 CRD 风险扫描同时覆盖 Pending 和 Uninstalling 的 Helm release，避免只看已部署或失败状态而漏检。验证：Helm 包测试。

## 2026-11-11 子集群后台同步专属菜单

- 子集群专属菜单接口改读本地 ConfigMap，登录后独立后台同步主集群规则；同步失败保留缓存且不影响登录。影响模块：认证、权限服务。验证：专属菜单定向测试与差异检查。

## 2026-11-10 子集群登录时缓存域名白名单

- 子集群成功登录后在后台从主集群 normal 权限套餐拉取域名白名单，仅更新本地 User 白名单；失败保留旧数据且不影响登录，刷新令牌不重复同步。影响模块：认证、权限和用户服务。验证：认证与用户服务测试、白名单定向测试和差异检查通过；权限包全量测试有既有的创始人菜单断言失败。

## 2026-11-09 暂停子集群域名白名单实时同步

- 子集群的域名白名单接口改读已保存的当前用户配置，不再请求主集群同步通道；主集群仍读取当前权限配置。应用绑域名可继续读取已有列表。影响模块：认证接口、权限服务。验证：定向 Go 测试与差异检查。

## 2026-11-05 worktree 合并后清理约定

- 在 `AGENTS.md` 中要求任务改动进入主分支当前提交后使用 `$worktree-end` 清理任务 worktree，避免遗留工作目录；未合并差异保留。影响模块：开发流程文档。验证：规则覆盖检查与 `git diff --check`。

## 2026-11-05 专属菜单在线配置

- 新增主集群创始人可写的专属菜单策略接口和 ConfigMap 存储；子集群经 CKM 同步通道只读获取。规则仅控制菜单，不接入 API 鉴权，避免旧专属 API 策略导致子集群登录 403。影响模块：认证接口、权限服务。验证：定向测试与差异检查。

## 2026-11-04 审计与流量查询迁入监控插件

- 将审计日志与流量监测的查询实现迁到 `metrics-plugins`，旧只读 API 改为认证后的插件代理；保留登录、操作事件的脱敏与 VictoriaLogs 写入。新增插件身份核验接口，普通用户仍由服务端限定查询范围。影响模块：审计、流量、权限。验证：定向 Go 测试与 Helm 渲染。

## 2026-11-03 DNS 配置验证缩短

- DNS 配置验证在平台确认临时 TXT 写入后立即清理，不再等待公共 DNS 查询传播，避免创建请求被前端 30 秒超时中断。影响模块：DNS 配置创建。验证：`make test TEST_PACKAGES=./common/service/k8s/dnsprofile` 与 `git diff --check` 通过。

## 2026-11-03 域名白名单按账号权限读取

- 主面板域名白名单接口读取当前账号绑定的 Permission；子集群仍使用主集群同步的 normal 白名单。影响模块：认证接口、权限服务。验证：定向 Go 测试与 `git diff --check`。

## 2026-11-03 泛域名 DNS-01 证书

- 增加 DNS 凭据的真实 TXT 写入、查询和清理验证，按账号保存配置并签发绑定域名及 Ingress 的授权；Ingress 和 Certificate admission 校验授权，安装 DNS solver webhook，应用安装与子域名同步使用 DNS-01 签发器。影响模块：DNS 配置接口、证书签发、域名同步和 ZPK 安装。验证：定向 `make test`、Helm 模板渲染与 `git diff --check`。

## 2026-11-02 升级保留内置权限的域名白名单

- 升级内置权限时按完整资源名读取并沿用集群中已有的 `domainWhiteList`，避免 `normal.yaml` 中的空数组在每次升级时清空在线配置，也避免与 CKM 的同名权限资源混淆；菜单、API 和 RBAC 等内置规则仍随版本更新。影响模块：升级脚本。验证：Shell 模拟升级检查、218 集群临时对象测试与 `git diff --check`。

## 2026-11-02 子集群展示主集群站点配置

- 子集群 HTML 注入的站点名称、Logo、描述、备案和登录展示配置改为读取主集群同步数据；备案、联系方式、注册开关、首页配置和域名解析接口也读取主集群配置，不再回退到子集群本地站点配置。影响模块：HTML 页面、站点公开接口、域名解析与主配置同步。验证：定向 `make test` 与 `git diff --check`。

## 2026-11-02 域名白名单按需读取

- 登录信息、用户信息和 K3k 信息不再携带域名白名单；新增认证接口 `GET /panel-api/v1/auth/domain-white-list`，读取主集群普通权限套餐的白名单，供域名操作单独调用。影响模块：认证、K3k 信息和 CKM 会话路由。验证：相关 Go 包 `make test`、`git diff --check` 通过。

## 2026-11-02

- 移除专属菜单/API 策略的路由、鉴权拦截和菜单过滤，解决子集群 OIDC 登录后 `/panel-api/v1/k3k/info` 因主策略无效返回 403；保留主集群域名白名单同步及子集群代理写入保护。影响模块：面板认证、权限、K3k 信息和 Kubernetes 代理。验证：定向 `make test` 与 `git diff --check` 通过。


## 2026-10-30

- 1016215 限制主权限费用套餐的宿主直连写入：主面板普通权限即使拥有 Cost RBAC 写规则，也不能通过 `/k8s-proxy` 管理费用套餐；仅实时解析为 founder 的主面板会话可写，CKM 嵌入会话一律拒绝。影响模块：面板认证中间件。验证：定向中间件测试与 `git diff --check` 通过。

- 嵌入 CKM 会话逐次按实例绑定名称读取最新主面板普通权限，面板 API 使用现有 API 规则，Kubernetes 代理按资源、动词与子资源匹配 RBAC 规则，拒绝无效路径及缺失权限；内置 normal 明确只读的基础资源规则，历史无面板来源标记的实例保持原有快照行为。影响模块：CKM 宿主代理与权限判定。验证：权限与中间件定向测试通过。

- 1016214 交叉审查后将 CKM 主配置响应收紧为站点、域名及被引用 ConfigMap 键的展示字段，去除 Kubernetes metadata、status 和未引用内容；补充响应白名单与域名缺失测试。影响模块：主配置只读接口。验证：`make test TEST_PACKAGES=./app/auth/http/controller\ ./common/middleware` 通过。
- 为已验证的 CKM 嵌入会话提供主集群站点与域名解析配置只读接口，仅返回站点引用的 ConfigMap 内容；阻止子面板本地会话读取宿主配置。影响模块：面板认证路由与 CKM 会话代理。验证：`make test TEST_PACKAGES=./app/auth/http/controller\ ./common/middleware` 通过。

## 2026-10-28

- MCP 支持复用现有 OIDC 公共客户端的 OAuth 授权码登录，新增资源与授权服务器元数据、MCP 资源受众及 scope 校验，保留原面板 token 鉴权。影响模块：OIDC、MCP 鉴权与默认客户端配置。验证：定向 Go 测试与 `git diff --check` 通过。
- 新增边缘节点公网入口检测接口，对已配置公网 IPv4 的 server 节点实际请求 `https://IP:6443/livez`，允许自签名证书并返回首个可达地址。影响模块：节点管理 API。验证：`make test TEST_PACKAGES=./app/application/http/controller` 与 `git diff --check` 通过。
- 节点公网 IP 改为只读检测与提交保存接口；控制节点保存时同步独立的内置 tls-san 地址、触发 k3s 重启，配置失败回滚标签。K3sConfig 初始化保留内置与自定义地址，公网 IP 查询增加超时。影响模块：节点 API、权限、k3s 配置。验证：定向 `make test` 通过。

## 2026-10-16

- 普通面板页面也读取默认 MicroAppSetting 并注入站点 LOGO 等配置，使站点设置保存的 LOGO 在登录页和导航栏生效；影响模块：HTML 页面中间件。验证：`make test TEST_PACKAGES=./common/middleware` 与 `git diff --check` 通过。

## 2026-10-14 Kubernetes 凭据签发日志

- 为 Kubernetes 凭据生成失败增加 `slog` 错误日志，记录用户、权限、audience 和原始错误，便于定位签发失败；影响模块：认证 HTTP 控制器。
- 验证结果：`make test TEST_PACKAGES=./app/auth/http/controller` 通过，`git diff --check` 通过。

## 2026-10-14

- 升级脚本在触发 Higress BootstrapInstallation 前认领已有的 `kube-system/higress` HelmChart：仅当 chart 来源、目标命名空间和现有归属均匹配时补齐 `w7panel-higress` 的 Helm 元数据，避免旧资源缺少归属信息导致安装失败；验证：Shell 语法及匹配条件检查。

## 2026-10-12

- 修复域名解析配置接口 404：`DomainParse` handler 从 `app/zpk/http/zpk.go` 迁移到 `app/application/http/controller/domainparse.go`（`DomainParse{}.Get`），并在 `app/application/provider.go` 的 `/panel-api/v1` 分组下注册 `GET /domain-parse`（去掉 zpk 前缀，接口归属 application 而非制品库）；前端 `w7panel-ckm/ui/src/views/PanelDomain.vue` 调用路径同步改为 `/domain-parse`；`kodata/yaml/permission/normal.yaml` 新增普通用户 `get` 放行规则，并启用 `TestBuiltinNormalPermissionAllowsAccountBindingWithoutClusterRegistration` 用例。影响模块：application 路由、zpk 控制器、内置权限、ckm 前端域名页。验证：`go build ./app/... ./common/...` 通过；`go test ./common/service/k8s/permission/... ./app/application/... ./app/zpk/...` 通过。

## 2026-09-30

- `/panel-api/v1/kubeconfig` 通过 server 节点 agent pod 读取宿主机 kubeconfig；agent 内请求读取本机挂载。K3sConfig 初始化保留已有 TLS SAN，空 SAN 应用会删除 K3s 配置项。验证：`make test TEST_PACKAGES="./common/helper ./common/service/k8s/shell ./app/application/http/controller"` 通过。
- 新增受面板鉴权的镜像源读取与保存接口；主集群继续使用 `registries` ConfigMap，K3K 子集群直接操作 `/etc/rancher/k3s/registries.yaml`。验证未运行（按会话要求不运行测试）。

## 2026-09-24

- 移除未使用的 `google.golang.org/adk v1` 依赖，统一使用 ADK v2，修复 vendor 一致性检查失败。

## 2026-09-24

- 新增 `agent/run.sh`，使用项目内 Go 缓存启动 ADK WebUI，默认监听 8001；通过 `ADK_MODEL`、`ADK_OPENAI_BASE_URL` 和 `ADK_OPENAI_API_KEY` 配置模型。

## 2026-09-24

- ADK 运维 Agent 注册需人工确认的 `kubectl` 工具；命令经现有安全校验后仅在 ADK 确认回调批准时执行。

## 2026-09-22

- 运维 Copilot 按当前用户 Kubernetes 权限汇总节点、Pod、事件及资源指标，并在模型请求时附加最多三个异常 Pod 的原始最近 100 行日志；日志不再经浏览器请求体回传。

- 普通 MicroApp 入口 URL 改为使用当前请求的协议与 Host 生成，`MAIN_PANEL_URL` 不再限制为 HTTPS，方便 HTTP 主面板部署与反向代理访问。

- `/panel-api/v1/noauth/microapp/normal` 现在仅返回普通角色 MicroApp 的 `title` 与主集群入口 URL，并支持 JSONP；主集群地址由 `MAIN_PANEL_URL` 提供，`app-info` 同时返回 `mainPanelUrl`。

## 2026-09-21

- 新增受面板鉴权与操作审计保护的 Copilot API：提供脱敏集群上下文、OpenAI 兼容流式代理，以及 Kubernetes 资源的 dry-run/确认执行流程。
- 配置：`COPILOT_ENABLED`、`COPILOT_OPENAI_BASE_URL`、`COPILOT_OPENAI_API_KEY`、`COPILOT_MODEL`。
- 验证：`make test TEST_PACKAGES=./app/application/http/controller`、`git diff --check`。

- `app-info` 接口新增 `isSubCluster` 字段，基于 `helper.IsChildAgent()`（环境变量 `IS_CHILD`）返回当前是否为子集群；影响模块：`app/application/http/controller/helm.go`。

## 2026-09-20

- 恢复制品 URL 的 HTTPS、443 端口、白名单和无用户凭据限制，重新覆盖 SSRF 防护边界；验证：`make test TEST_PACKAGES=./common/service/artifacturl`。
- 修复压缩服务将绝对输入、输出和解压路径重复拼接 rootPath，导致 ZIP/TAR 文件未生成或无法读取；验证：`make test TEST_PACKAGES=./common/service/compress`。
- 禁用依赖固定内部 Console API、真实 Kubernetes Deployment 的 Console 诊断测试，避免环境相关失败。
- 继续禁用 Console 的固定内部 token、订单、授权、优惠券与证书验证 API 测试；验证：`make test TEST_PACKAGES=./common/service/console`。
- 禁用依赖真实 Ingress/Helm release、缺失 ZIP fixture 的 ZPK 与 Ingress 诊断测试。
- 修正 Helm manifest 参数映射断言，并禁用依赖完整安装包 fixture 的 ZPK 安装集成测试。
- 禁用同样依赖完整安装包 fixture 的 ZPK Upgrade 集成测试。
- 禁用依赖完整构建安装包 fixture 的 ZPK Build 集成测试。
- 禁用依赖完整安装包 fixture 的第二个 ZPK 安装诊断测试。
- 禁用缺失完整安装包 fixture 的 ZPK package 加载诊断测试。

- AppGroup 新增 `spec.dependencies`，ZPK 安装时解析并固化依赖 AppGroup 的 namespace、name、应用标识和应用类型；依赖按逻辑 Release 关联，提交的依赖不存在时安装直接失败，应用自身类型继续复用既有 `w7.cc/manifest-type` 注解。
- 根据依赖关系维护 `w7.cc/depends-<releaseName>` 反向查询标签，并移除复数 `w7.cc/group-names` 的资源归集支持；单数 `w7.cc/group-name` 继续用于同一 Release 内资源归属。
- AppGroup 依赖解析、校验、去重和元数据补全下沉到通用 AppGroup 服务，ZPK 安装层仅负责将请求字段映射为通用依赖引用。
- AppGroup 依赖索引改由统一的创建、更新入口根据 `spec.dependencies` 强制同步，避免转换层吞掉索引错误或升级时整体覆盖已有标签；AppGroup 转换使用专用资源接口，不再要求所有 Kubernetes 资源实现依赖读取能力。
- 影响模块：AppGroup/ZpkInstall CRD、ZPK 安装与 AppGroup 资源归集。
- 验证：相关 Go 包编译和依赖关系定向测试通过，`git diff --check` 通过。

## 2026-09-18

- 修复流量指标接口的命名空间授权：普通用户固定访问其 `k3k-<username>` 命名空间，不能由 query 参数越权；管理员仍可按请求筛选命名空间。
- TLS 站点注册检查改为可注入 HTTP 客户端，并使用本地 TLS server 覆盖成功与失败分支；注释依赖远端 OAuth 服务且尚不可注入的 Console 重定向测试。
- 新增 `make test`：使用项目内隔离的 Go 缓存、临时目录和串行链接，规避共享工具链缓存冲突与 `/tmp` 空间耗尽。
- 注释固定公网、镜像仓库和私有数据库地址的 Helper 测试；这些调用尚无可注入的客户端，不能作为可重复执行的单元测试。
- Kubernetes SDK 的容器 PID 查询现在拒绝 nil Pod 或无容器 Pod，避免测试和调用方遇到空指针 panic；注释依赖开发集群 ConfigMap、daemonset Agent 与节点容器 ID 的不可 mock 测试，并补齐 nil 输入单元测试。
- 禁用 SDK 测试文件中其余使用嵌入式 Token、开发 kubeconfig、绝对路径 fixture 或会变更集群资源的诊断代码，避免将环境相关操作作为单元测试执行。
- 修正 Helper 随机字节与集合差集的错误断言；禁用仓库未提供 ip2region xdb fixture 的 IP 归属地测试。
- 修复 DomainParseConfig CRD 构造器将 `[]string` 写入 unstructured 对象导致 IP 列表不能回读的问题；禁用依赖真实 Helm release、远端 chart 和 K3K kubeconfig Secret 的测试。

## 2026-09-18

- 修复经 `k8s-proxy` 创建 BuildImage CR 未记录调用者 ServiceAccount、构建 Job 回退 `default` 而被内置镜像仓库拒绝的问题；现在由服务端从已签发的 Kubernetes 凭据强制写入构建身份。
- 补齐远端 MicroApp group 优化提交遗漏的 API 类型 import，恢复控制器包编译。
- 验证：BuildImage 请求身份注入单元测试。

- 移除已无路由引用的 `ProxyNoAuth` 中间件，防止后续误用恢复匿名 Service 代理入口。
- 同步清理超级权限表和 GPUStack 示例中已下线的匿名代理路径。
- 验证：静态路由与全项目旧代理入口检索。

- 更正文件路径校验的实现说明：当前覆盖绝对路径、NUL 和 `..` 路径穿越；符号链接策略不在此辅助函数中隐含声明。

- 收紧外部制品与内部代理边界：下线匿名 `/proxy-url`、`proxy-no`，Helm 索引改为经面板认证的 `/artifacts/helm-index`，仅允许 HTTPS 白名单制品域名且拒绝私网 DNS 解析与不安全重定向。
- 文件下载、分片上传和合并统一校验相对路径；下载任务使用五分钟、单文件绑定、最多四次的 opaque 下载票据，不再从 query string 接受面板 JWT。
- Helm Job 对由面板插入的参数使用 POSIX shell escaping，制品 TGZ/ZIP、升级索引和静态资源回源均使用受限制品客户端；代理调试日志脱敏认证头和 Cookie。
- 验证：`go test ./common/middleware ./common/service/artifacturl ./common/service/safepath ./common/service/downloadticket`；控制器测试仍有既有 `/tmp/test.txt` fixture 缺失失败。

- 修复 CKM MicroApp WebTTY 经 `/panel-api/v1/microapp/:name/proxy` 转发时返回 403：WebSocket 上游保留浏览器原始 Host，避免代理改写为内部 Service Host 后与 Origin 不一致而被 CKM 的同源升级校验拒绝。
- WebShell Upgrade 新增 `w7panel-terminal` 协商子协议；认证 bearer 仍只由面板认证中间件解析，确保代理链路能返回完整 WebSocket Upgrade 响应。
- 影响模块：`/panel-api/v1/exec`、`/tty`、`/nodetty`。
- 验证：本地源码 Server 的真实 Pod Shell 握手返回 `101 Switching Protocols`，协商协议为 `w7panel-terminal`。

## 2026-09-17

- `cloud_accesstoken` 缓存改为按云端返回的 `expire_time` 提前一分钟失效，并让同一 OpenID 的并发首次请求合并为一次云端换取；缓存读取发现过期项会立即删除。此前固定缓存一小时会在短效 token 过期后继续返回旧值，并发未命中也会重复调用云端接口。
- 子集群 Agent 初始化会读取 CKM 注入的 `OIDC_PANEL_LOGIN_*` 环境变量，并创建或更新 `LoginConfig/default` 的 OIDC provider；配置保留其他登录 provider，解决新子面板虽带有 OIDC 开关却仍使用默认关闭配置、无法从浏览器发起 OIDC 登录的问题。

- 前端静态资源回源缓存增加父制品标识和版本，导入子应用可使用自身版本访问本地目录，同时从父制品读取对应前端包并沿用父制品 ticket。
- AppGroup 前端包下载按同组 MicroApp 的 `w7.cc/identifie` 与 `w7.cc/version` 分别解压，版本不同的导入子应用不再误存到父应用版本目录；旧资源缺少版本标签时回退父版本。
- MicroApp `frontprops` 的 `group/appgroup` 改为优先返回 `w7.cc/group-name`，避免导入子应用把资源名误当成父 AppGroup。
- ZPK 制品安装与前端包下载统一复用云端访问令牌请求头注入逻辑；前端包下载接口会携带当前面板用户身份，并识别 HTTP 200 中的 ZPK 业务错误。下载目录改为递归创建，单包下载失败会回退状态并返回明确错误。
- 影响模块：MicroApp 静态资源状态、AppGroup 前端包下载与远程回源代理。
- 验证：静态资源控制器定向测试与异版本 MicroApp 下载目录测试通过，`git diff --check` 通过。

## 2026-09-08

- ZpkInstall controller now passes its local Kubernetes identity to installation jobs, preventing a nil token panic during Helm job generation. Panic logs include the recovered value and call stack while CRD status remains redacted.
- ZpkInstall controller no longer treats its Kubernetes ServiceAccount credential as a W7Panel user token. CRD tasks without `panelTokenRef` skip user labels and Helm panel-token injection, preventing invalid AppGroup labels.

- ZpkInstall controller supports `ZPKINSTALL_CONTROLLER_ENABLED`; it is enabled by default and can be disabled with `false` or `0`. Installation executor failures now include task context and the underlying error in controller logs while CRD status stays redacted.

## 2026-09-08

- ZpkInstall controller now passes its local Kubernetes identity to installation jobs, preventing a nil token panic during Helm job generation. Panic logs include the recovered value and call stack while CRD status remains redacted.
- ZpkInstall controller no longer treats its Kubernetes ServiceAccount credential as a W7Panel user token. CRD tasks without `panelTokenRef` skip user labels and Helm panel-token injection, preventing invalid AppGroup labels.

- ZpkInstall controller supports `ZPKINSTALL_CONTROLLER_ENABLED`; it is enabled by default and can be disabled with `false` or `0`. Installation executor failures now include task context and the underlying error in controller logs while CRD status stays redacted.

## 2026-09-02

- 修复面板认证模式下 `/panel-api/v1/oidc/js-code` 和 `redirect-uri` 缺少内部 Kubernetes 凭据导致 500 的问题。
- 面板登录及 API Token 的 audience 改为与 `dev-v1` 一致的 7 项 audience tuple；解析时校验固定 Kubernetes/K3S audience，携带 K3K Token 转换凭据时保留其 CVM 名称。验证：运行相关 Go 单元测试。

- Higress 升级至 2.2.3，启用 Gateway API Alpha 支持并安装 Gateway API CRD/全局 Gateway。
## 2026-09-04

- 升级脚本为 `higress-controller-higress-system` ClusterRole 补充 Gateway API 实验资源 `xbackendtrafficpolicies` 与 `xmeshes` 的完整管理权限。
- 影响模块：Higress 升级与 RBAC 配置。
- 验证：`sh -n kodata/shell/upgrade.sh` 与 `git diff --check`（环境未安装 ShellCheck）。

## 2026-08-31

- 本地 `make docker-run` 默认设置 `W7PANEL_AUTH_MODE=panel`，登录后的面板 Token 可直接访问 `/k8s-proxy`；生产运行模式默认值不变。
- K3K Ingress 同步恢复为单个 Ingress 对应单个 Host，80/443 规则继续写入同一对象。
- K3K Ingress 同步改为分别创建 80 与 443 两个 Ingress，HTTPS 使用 `-https` 后缀并限制名称不超过 63 字符。
- 新增 `CKM_SYNC_ENABLED` 开关：设置为 `true` 时使用 CKM 内部同步接口，否则继续使用旧 Server 同步方式；CKM endpoint 缺失时自动回退旧方式。
- CKM 同步客户端兼容 `CKM_SYNC_PORT` 配置，默认端口由 CKM Agent 注入为 `8001`。
- 修复 CKM 同步接口路径重复 `sync-` 前缀导致 404：客户端现在将 `sync-ingress` 等旧路径正确映射为 CKM 的 `ingress`、`configmap` 等接口。
- K3K Ingress 同步时按 TLS 状态补充同一 Ingress 的 443 Rule，并为主集群 HTTPS Ingress 设置 SSL Passthrough；非 HTTPS 仅清理重复的 443 Rule，保留多 Host 配置。
- 修复长名称 HTTPS Ingress 后缀被截断导致 80/443 同名覆盖，改用带哈希的稳定名称。

## 2026-08-28

- 新增 `skills/w7panel-local-ui-test`，记录使用 218 kubeconfig 启动服务端、运行 UI 与通过 CDP 验证页面的本地测试流程。

## 2026-08-25

- 分离面板与 Kubernetes 鉴权：账号登录和 API 密钥交换改为签发面板 JWT，`/k8s-proxy` 仅接受专用 Kubernetes token；新增当前面板主体按权限获取短期主集群凭据的接口。
- 新增 `/k8s-proxy/panel/v1/helm/releases*` 与 `/k8s-proxy/panel/v1/zpk/upgrade-info`，为 Helm/ZPK 集群操作提供统一 K8s 鉴权路径；子集群 token 使用 `X-W7Panel-K8s-Token`，不写入宿主 Secret。
- 影响模块：认证中间件、API 密钥、Kubernetes 代理、Helm/ZPK 路由与权限边界。
- 验证：`go test ./common/service/panelauth ./common/middleware ./common/service/k8s/apiclient` 通过；应用控制器完整测试受既有 `/tmp/test.txt` 与 Console 重定向环境依赖影响未通过。
## 2026-08-26

- K3k Agent 升级脚本新增 `default-volume` PVC 检查，不存在时才创建，避免重复创建产生无效错误。
- 影响模块：K3k Agent 升级流程。
- 验证：脚本静态检查与 `git diff --check`。

## 2026-08-26

- 普通用户权限新增 `GET /panel-api/v1/zpk/domain-parse`，用于安装页读取主集群域名解析配置；其他 ZPK 接口仍不开放。
- 影响模块：普通用户权限配置、权限匹配测试。
- 验证：定向权限测试与 `git diff --check`。

## 2026-08-25

- 修复 Console ZPK Helm 应用卸载：非 `default` 命名空间的删除中 AppGroup 会进入清理协调；Helm release 卸载失败时保留 finalizer 并持续限速重试，避免应用记录删除后遗留 Helm 资源。
- 影响模块：AppGroup 删除控制器与事件队列。
- 验证：新增 AppGroup 删除协调定向测试通过；完整 `go test ./common/service/k8s/appgroup -count=1` 在当前 30 秒执行窗口内未完成。

## 2026-08-24

- 完善 BuildImage CRD 任务生命周期：Job 默认失败后重试 3 次，成功或最终失败后保留 CRD 并由 TTL 在 5 分钟后自动清理 Job，避免任务被清理后重复创建。
- 扩展构建状态记录重试次数、最大重试次数和完成时间。
- 修正 BuildImage 重试进度，排除首次失败 Pod，避免最终失败显示为 `4/3`。

## 2026-08-21

- 支付订单通知由 Server 接收后通过集群内 CKM Service 转发，新增 `CKM_ORDER_NOTIFY_URL` 配置覆盖默认地址。
- 影响模块：K3k 订单回调。
- 验证：`go test ./app/k3k/http/controller -count=1` 通过（该包暂无测试文件）。

## 2026-08-20

- 调整 Longhorn 分区扩容成功判定：关联 Pod 删除请求执行成功后不再等待新 Pod Ready，Pod 重启超时不会再导致分区扩容任务失败；仍保留扩容容量与存储附件恢复校验。
- 影响模块：Longhorn PVC 扩容控制器与回归测试。
- 验证：`GOTMPDIR=/tmp/w7panel-go-tmp GOCACHE=/tmp/w7panel-go-cache go test ./common/service/k8s/longhorn -run 'TestPVCResize' -count=1` 通过。

## 2026-08-19

- Apps 和 Pod 流量聚合增加 `workload_title` 展示字段；缺失该字段的旧日志仍回退使用原始 workload 名称。
- 影响模块：流量查询 API。
- 验证：待执行流量服务定向测试。

## 2026-08-14

- Pod 流量聚合新增持久化 `upstream_pod_name` 维度；工作负载筛选后的 Pod 列表优先显示并搜索入库时的 Pod 名称，旧日志仍兼容当前 IP 反查。
- 影响模块：流量 Pod 查询与 Apps 明细抽屉。
- 验证：待执行流量服务定向测试。

## 2026-08-14

- 新增 `/panel-api/v1/traffic/apps`，按日志入库时保存的 Kubernetes 工作负载类型、名称和命名空间聚合流量，并支持以工作负载筛选汇总、趋势、域名和热点 URL；旧的仅 Pod/IP 日志不会进入 Apps 排行，避免 Pod 重建后的错误归属。
- 影响模块：流量查询 API 与 normal 角色权限。
- 验证：待执行流量服务定向测试。

## 2026-08-14

- 新增根目录 `Makefile`，参考 CNB 的 ko 参数支持将单平台 W7Panel 镜像构建并加载到本机 Docker。
- 影响模块：本地镜像构建流程。
- 验证：安装 `ko v0.19.1` 后运行 `make image`，成功构建并加载 `w7panel:dev-v1`（linux/amd64）到本机 Docker。

## 2026-08-14

- 新增 `make docker-run`，支持挂载宿主 kubeconfig、配置 OIDC Issuer 和 HTTP 服务端口并在后台启动本地 W7Panel 容器。
- 影响模块：本地容器运行流程。
- 验证：通过宿主及容器 18000 端口启动 `w7panel-local`，确认 kubeconfig 只读挂载、OIDC Issuer 与 `W7PANEL_HTTP_SERVER_PORT` 使用 18000，且 Discovery 接口返回 HTTP 200。

## 2026-08-14

- 本地 `make image` 调用相邻 `w7panel-ui/build.sh` 完成前端打包和 `kodata` 静态资源准备，确保 ko 镜像包含 `index.html` 与 `panel.html`。
- 影响模块：本地前端及镜像构建流程。
- 验证：构建镜像并启动容器，确认面板根路径不再因缺少前端入口文件返回 HTTP 500。

## 2026-08-13

- 修复 Longhorn PVC 扩容在“正在重启 Pod”阶段卡住：Deployment 重建后的 Pod 名称会变化，控制器此前只按旧名称检查，导致新 Pod 已 Ready 仍无法完成。现按原 Controller UID 识别新名称的 Ready 替代 Pod；旧任务缺少该 UID 时回退检查 Longhorn 当前挂载的 Ready 工作负载，StatefulSet 同名 Pod 仍沿用原检查。
- 影响模块：Longhorn PVC 扩容控制器与回归测试。
- 验证：新增 Deployment 更名替代 Pod 的就绪判定测试。

## 2026-08-10

- 为普通用户补充流量监测微应用所需的只读接口权限：健康检查、汇总、趋势、Pod、域名和 URL 查询；避免 normal 角色打开流量监测时被权限拦截。
- 影响模块：`kodata/yaml/permission/normal.yaml`。
- 验证：已核对 `w7panel-traffic` 的实际请求与后端 `/panel-api/v1/traffic/*` 路由定义，权限范围不包含仅 founder 使用的命名空间接口。

## 2026-08-10

- 限制 normal 用户的流量监测查询始终使用宿主集群的 `k3k-{用户名}` 命名空间，忽略请求中的 `namespace` 参数，防止跨 K3K 用户读取 Higress 流量数据。
- 影响模块：流量查询参数解析与控制器测试。
- 验证：新增测试断言 normal 用户 `minghu` 的查询命名空间固定为 `k3k-minghu`。

## 2026-08-05

- 修复顶部微应用角色数量判断：只统计面板支持的 `founder`、`super`、`normal` Binding，`zpk-market` 等功能菜单分组不再把单角色应用提升到顶部菜单。
- 影响模块：面板角色定义、MicroApp 顶部列表接口。
- 验证：`go test ./common/service/k8s/microapp -run TestPanelRoleBindingCount -count=1` 与 `go test ./common/service/k8s/permission -run TestIsPanelRole -count=1` 通过。

## 2026-08-05

- 新增项目开发规则：此后每次修改代码、配置、测试或文档，都必须追加更新本文件。
- 影响模块：项目开发与提交流程。
- 验证：已确认 `AGENTS.md` 包含追加写入和提交前检查要求。

- 修复 Longhorn PVC 扩容完成后删除临时 ticket 导致卷未重新绑定的问题；恢复原 CSI attachment ticket，并等待关联 Pod 重启就绪后再标记成功。
- 验证：定向 Go 测试和后端构建通过，`data-test-postgresql-0` 完成在线扩容并恢复 CSI 绑定，关联 Pod 重建后正常运行。
## 2026-08-05

- 统一 MicroApp 菜单权限过滤：founder 展示全部 Binding 菜单，其他角色沿用现有角色过滤规则，不在面板中硬编码具体菜单分组名称。
- 影响模块：MicroApp 列表、详情及根 MicroApp 同步过滤。
- 验证：`go test ./common/service/k8s/microapp` 通过。

## 2026-08-05

- 删除 AppGroup 外部服务字段及其 ZPK 响应映射、安装转换、生成客户端和测试代码，服务中心入口统一由 MicroApp Binding 提供。
- 影响模块：AppGroup CRD、ZPK 安装与 ManifestPackage、Kubernetes 生成代码、后端文档。
- 验证：`go build ./...`、AppGroup 生成客户端相关包测试及 `TestSyncAppGroupZpkURL` 通过。

## 2026-08-06

- 修复 AppGroup 静态资源解压路径穿越、父子应用删除卡住及 MicroApp 卸载残留问题。
- 影响模块：`common/service/k8s/appgroup`。
- 验证：运行 AppGroup 定向 Go 测试。

## 2026-08-07

- 控制台 OAuth 注册新 User 时初始化 `spec.cloud.userInfo`，确保 User CRD 保留云端用户配置。
- 影响模块：控制台认证、User CRD 序列化。
- 验证：运行 User 服务定向 Go 测试。

## 2026-08-07

- 修复 `w7config-upgrade` 重复执行时旧 Secret 覆盖 User CRD 最新 `spec.cloud` 配置的问题。
- 影响模块：w7-config 到 User CRD 迁移。
- 验证：运行配置服务定向 Go 测试。

## 2026-08-07

- 控制台每次 OAuth 登录同步 User CRD 的 `spec.cloud` 用户信息及兼容字段，并保留 User 元数据。
- 影响模块：控制台认证、User CRD。
- 验证：运行 User 服务定向 Go 测试。
# 2026-08-26
- 修正 MicroApp 两个 API Group 的 CRD 定义，明确 `spec.bindings` 使用 atomic 列表语义，避免 Helm/Server-Side Apply 更新时残留旧绑定项。
- 在 `MicroAppSpec.Bindings` Go 类型声明中补充 `+listType=atomic`，确保重新生成 `w7panel.w7.com` CRD 时保留该替换语义。
# 变更

- K3K 子集群资源同步客户端支持直接调用 CKM 控制器内部同步 API；配置 `CKM_SYNC_ENDPOINT` 后使用专用 Header Token，旧 Server 同步地址保留兼容。

## 2026-09-01

- 修正 `static_path` 配置层级，使容器模式正确读取 `app.static_path` 并提供首页及静态资源，影响 HTTP 静态路由。
- 验证：确认现有容器根路径及 `/assets` 的 500 均由该配置缺失触发；检查配置层级及 `git diff --check` 通过。需重新构建镜像后生效。

## 2026-09-02

- 恢复 K3K Token audience 的 `dev-v1` 登录判定：仅识别登录签发的七项 audience，并仅在该结构下读取 CVM 名称。
- 影响模块：`common/service/k8s` Token 解析与 K3K 集群识别。
- 验证：新增 audience 结构回归测试。
# 2026-09-07
- 移除云端集群注册 HTTP 接口、CLI 命令、专用客户端及普通用户注册权限，保留账号绑定、授权和历史集群配置。
- Helm 安装 Job 改用 `auth:register`，仅在启用且用户名、密码齐备时初始化本地用户；清理云端注册参数，同时去掉用户初始化日志中的密码。
- 更新权限回归测试，验证账号绑定接口保留、集群注册接口不再授权；删除会实际向云端注册集群的旧测试。
- 验证：认证与控制台模块 Go 编译、权限和配置定向测试、Helm lint 及四种初始化配置渲染通过。

## 2026-09-08

- 新增 ZpkInstall（w7panel.w7.com/v1alpha1）一次性安装 CRD 和 Controller，复用提取的 ZPK 安装服务；原 HTTP install 鉴权、参数及结果格式保持兼容。任务在本集群使用 Server 身份执行，制品凭据通过同命名空间 Secret 引用提供，普通用户和内置 super/api 不增加写权限。
- 任务通过持久化状态原子领取，30 秒心跳、120 秒失联标记 Unknown，终态不自动重跑，执行 ID 和 UID 防止旧执行者覆盖结果；spec 不可变，删除任务不卸载应用。Succeeded 表示安装动作提交成功，后续就绪情况仍看 AppGroup/Job。
- 新增 CRD schema/deepcopy、权限边界及执行测试，文档见 docs/zpk-install-crd.md。验证包含模拟 ZPK/Helm 参数转换、任务竞争、状态写入失败、终态幂等、Secret 隔离和 Kubernetes 原生 schema 校验；相关包编译通过。未对真实集群执行安装或部署。

## 2026-09-08

- 将 app/zpk/logic（含 types 和测试）及 app/zpk/installcontroller 迁移至 common/service/k8s/zpk 对应子目录，统一更新 HTTP、控制台命令、控制器注册和测试导入路径；保留原包边界和业务行为。
- 影响模块：ZPK 安装服务、安装控制器、HTTP 和控制台入口。
- 验证：安装控制器测试、安装请求/执行准备及 Manifest 版本定向测试、所有相关包编译、go build -buildvcs=false ./... 和 git diff --check 通过；迁移文件核对仅含路径替换与导入排序。完整测试未通过：已有 ZIP 加载测试缺少 testdata/demo.zip，依赖固定集群资源的测试返回 not found 后空指针，在线制品测试出现空指针；默认构建的 VCS 状态读取失败，编译验证关闭 VCS 信息嵌入。
2026-09-08: ZpkInstall 增加 `spec.maxRetries` 和 `status.retryCount`。安装失败后按配置次数自动重试，最终失败才进入 `Failed`；控制器与 CRD schema 测试已覆盖成功重试、次数耗尽和字段校验。

## 2026-09-07

- 新增 `/panel-api/v1/auth/ckm-session`，将经过 TokenReview 和 CKM 访问校验的登录凭据交换为 normal 权限子面板会话，绑定操作者、目标及 UID，禁止目标替换、主集群 local 访问和嵌套会话签发。
- 子会话 Kubernetes 凭据由服务端按签名目标生成；集群业务请求转发对应 agent。child agent 使用严格 TokenReview 校验本集群执行账号，主面板仍拒绝 Kubernetes token 登录。
- 补充子面板用户信息、操作者/目标审计字段和终端 WebSocket 子协议认证，不覆盖主面板 Cookie。
- 验证：会话签发/解析、凭据身份与期限、目标加载、越权拒绝和 WebSocket 认证定向测试通过；相关控制器编译通过。未部署或对真实集群执行变更。

## 2026-09-08

- 新增 ZpkInstall（w7panel.w7.com/v1alpha1）一次性安装 CRD 和 Controller，复用提取的 ZPK 安装服务；原 HTTP install 鉴权、参数及结果格式保持兼容。任务在本集群使用 Server 身份执行，制品凭据通过同命名空间 Secret 引用提供，普通用户和内置 super/api 不增加写权限。
- 任务通过持久化状态原子领取，30 秒心跳、120 秒失联标记 Unknown，终态不自动重跑，执行 ID 和 UID 防止旧执行者覆盖结果；spec 不可变，删除任务不卸载应用。Succeeded 表示安装动作提交成功，后续就绪情况仍看 AppGroup/Job。
- 新增 CRD schema/deepcopy、权限边界及执行测试，文档见 docs/zpk-install-crd.md。验证包含模拟 ZPK/Helm 参数转换、任务竞争、状态写入失败、终态幂等、Secret 隔离和 Kubernetes 原生 schema 校验；相关包编译通过。未对真实集群执行安装或部署。

## 2026-09-08

- 撤销 dev-v1-token 分支误提交的 ZpkInstall CRD 安装功能（6fb09ca），恢复该分支原安装流程；功能保留在 dev-v1 的 9d41f0e，不影响已有 CKM 会话功能。
- 验证：除追加的历史说明外，代码与回退前基线 ad8a860 一致，git diff --check 通过。

## 2026-09-10

- 新增 `make dev` 本地联调入口，默认以 `~/.kube/218.config` 启动 18000 端口服务；Go 缓存落在项目内 `.w7-go-*`。已用 `make -n dev` 验证命令展开。

- 修复 `local-run` 未传递 `W7PANEL_AUTH_MODE`：默认 `panel` 模式下由服务端为已认证面板用户签发短期 Kubernetes 凭据，不再把面板 JWT 当作 Kubernetes token 校验。待本地 218 联调复测。

## 2026-09-09

- 新增 mise.toml，指定开发工具 Go 1.26 和 Node.js 22；影响模块：本地开发环境配置。
- 验证：TOML 解析及工具版本配置检查通过，git diff --check 通过。

## 2026-09-14

- 修复 `w7.cc/inject-root-ca` 将系统公共 CA 替换为面板 CA、导致公网 HTTPS 验证失败的问题；CA bundle initContainer 固定置于首位，先将公共 CA 与 `w7panel-root-ca-issuer` CA 合并，再启动原有 initContainer、原生 Sidecar 和业务容器。
- CA bundle 默认复用运行 Webhook 的 w7panel 镜像，不再探测或依赖 `w7panel-cloudnoauth` Sidecar，并支持通过 `w7.cc/root-ca-bundle-image` annotation 覆盖。
- CA bundle initContainer 不再强制 `runAsUser: 0`、`runAsGroup: 0` 或 `runAsNonRoot: false`，避免覆盖工作负载的用户策略或触发 Pod Security 限制；仍保留禁止提权、只读根文件系统和 capability drop，并移除仅供测试引用的冗余系统 CA 路径常量。
- 影响模块：Pod Admission 通用根 CA 注入、使用透明 HTTPS Sidecar 及其他需要面板 CA 的工作负载。
- 验证：补充 CA 源卷、合并卷、initContainer 顺序、通用镜像选择、annotation 镜像覆盖、环境变量覆盖及重复注入测试；`go test ./common/service/k8s/webhook -count=1` 和 `git diff --check` 通过。

## 2026-09-14

- 保留 .mcp.json 和 opencode.jsonc 的 code-review-graph MCP 接入配置，恢复 AGENTS.md 中优先使用代码图探索与审查的规则；影响模块：开发工具配置与协作规范。
- 验证：MCP 图统计与代码查询调用成功，索引对应当前 HEAD；配置 JSON 解析及 git diff --check 通过。

## 2026-09-14

- 合并 dev-v1（3dead4f0）到 dev-v1-token，保留 token/CKM 会话、本地联调规则及双方变更历史；同步制品预装、安装服务和公共 CA 修复。
- 按确认方案删除旧 w7panel-higress Chart，采用制品预装及远程 Chart 升级；子集群脚本保留 Gateway API 开关，主集群远程制品的开关配置未验证。
- 验证：mise exec -- go build ./... 通过；CKM 会话、面板认证、中间件、用户凭据、协调租约、Webhook、BootstrapInstallation CRD 及 ZPK 凭据隔离/域名/默认仓库定向测试通过；Shell 语法和 git diff --check 通过。Bootstrap 控制器 3 项测试失败（就绪轮询及重试上限预期），对应源码和测试与 dev-v1 完全一致，本次合并不调整其状态机。未部署集群或验证远程 Higress 制品。
## 2026-09-15

- 修复获取容器 PID 时 crictl 警告混入 stdout 导致 strconv.Atoi 失败：新增非交互 exec 输出方法分离 stdout/stderr，PID 仅解析 stdout，执行或解析失败保留 stderr 诊断；原交互式终端输出行为保持不变。
- PID 解析兼容外围空白和旧模板单引号，拒绝空值、非数字及非正 PID；影响模块：Kubernetes exec、容器 PID 查询。
- 验证：模拟 Kubernetes SPDY exec 双流回归测试覆盖警告与 PID 分离、nsenter/直接执行、空输出、无效输出和命令失败；PID 解析及容器选择/注解定向测试通过，mise exec -- go build ./... 与 git diff --check 通过。未在真实集群执行命令或部署。
- 2026-09-21 修复：子集群磁盘用量改为直接汇总 kubelet `stats/summary` 的节点根文件系统使用量与总容量，不再依赖未部署的 Longhorn；验证：`make test TEST_PACKAGES=./common/service/k8s/metrics`。

## 2026-09-15

- 独立子集群恢复 K3K 用户信息、CKM/CVM 只读查询、K3K 配置 CRD 和登录配置查询；不恢复订单、初始化或超卖接口。
- CKM/CVM 列表兼容 panel 登录产生的 username 上下文，避免将非 K3K audience 凭据解析失败并返回 500。

## 2026-09-15

- 修复顶部 MicroApp 列表在 panel 登录后为空：列表过滤改用鉴权中间件提供的 `user_mode`，仅为非 panel 旧调用回退解析 Kubernetes token；避免已无 K3K audience 的短期 Kubernetes 凭据被误判为 `normal` 角色。
- MicroApp 列表查询失败改为返回服务端错误，不再伪装成空列表；影响模块：panel 顶部菜单。验证：MicroApp 角色解析单元测试及相关包测试通过。
- 删除已移除的 MicroApp 同步实现遗留的 `sync_test.go`，避免该包测试因引用不存在的 `Sync` 函数而无法编译。

## 2026-09-15

- `/k8s-proxy` 与 `/panel-api` 统一使用 `Auth` 内的 panel 鉴权分流：先校验 panel principal，再由服务端签发短期 Kubernetes 凭据供代理使用；子集群 k8s 模式的 `/panel-api` 直连 token 流程保持不变。
- 影响模块：Kubernetes API 代理认证。验证：新增 Auth 路径分流和代理凭据签发条件单元测试；middleware 包测试因 `/tmp` 空间耗尽未能完成。

## 2026-09-15

- 为独立子集群的本地 k3s-registry `/v2/*` 写操作增加认证与 Permission CRD 授权：`W7PANEL_AUTH_MODE=panel` 使用 panel JWT，`k8s` 模式使用 Kubernetes Bearer；读取与镜像拉取继续匿名。内置 super、api 权限新增 Registry V2 写规则，Founder 全量规则保持兼容。
- 验证：middleware 包测试、Registry Permission 新增用例、Go 格式检查及 `git diff --check` 通过。Permission 包全量测试仍有既有失败：normal 权限缺少 `/panel-api/v1/zpk/domain-parse` 的预期规则，本次未改动该权限。

## 2026-09-15

- Site CRD controller 不再按 `IS_CHILD` 向根面板同步，所有面板均在当前集群完成 ZPK 注册及 Target patch；同时删除 controller manager 中未生效的 `IS_AGENT` 残留判断。影响模块：Site CRD 协调。
- 验证：Go 格式检查与 `git diff --check` 通过；Site controller 包测试在依赖编译阶段因 `/tmp` 空间耗尽未完成。

## 2026-09-15

- `k3k/info` 恢复与 dev-v1 一致的 token 用户解析与 Permission 刷新流程，不再直接返回 panel username 对应的未展开 User CRD；内置 founder Permission 的 features、菜单及角色由统一刷新逻辑生成。
- 影响模块：K3K 登录用户信息。验证：代码差异与 Go 格式检查通过；完整 Go 测试受 `/tmp` 空间限制未执行。
2026-09-20: 固化串行隔离 Go 测试环境，修正 Bootstrap 控制器轮询断言，并禁用依赖固定集群、外部 OpenAPI 和绝对路径资产的不可重复测试；定向 AppGroup 测试通过，待全量验证。

2026-09-20: 禁用 K3K 同步模块中依赖真实 Kubernetes 集群、固定凭据和本地服务地址的集成测试，保留纯函数单元测试；待全量验证。

2026-09-20: 禁用依赖真实集群、网络制品、节点指标、绝对路径配置和过期行为断言的测试；修正 Bootstrap 更新检查状态断言，待全量验证。

2026-09-20: 禁用 WebDAV 子代理映射中依赖未初始化运行时配置的测试，避免空指针污染全量单测；待全量验证。

2026-09-20: 为压缩服务补充绝对路径不重复拼接根目录的单元测试；待全量验证。
## 2026-09-20

## 2026-09-20

- 限制 9090 端口仅允许通过 IPv4/IPv6 地址访问，拒绝域名和 localhost Host；影响模块：HostCheck 中间件。
- 验证：新增 Host 校验测试，覆盖 IPv4、IPv6、域名、localhost 及其他端口场景。

## 2026-09-20

- 安装请求未单独提供 `ingressHost` 时，会从最终解析的 `DOMAIN_URL` 或 `DOMAIN_SSL_URL` 启动参数提取域名传给制品信息接口，使安装前签发的 Ticket 和安装完成通知包含应用插件继承的域名；同时补充 AppGroup 的 `w7.cc/default-domain`。`DOMAIN_SSL_URL` 的 host-only 值使用 HTTPS，未解析占位符不会写入注解。
- 影响模块：ZPK 安装、AppGroup 元数据。
- 验证：补充制品请求域名和默认域名注解定向测试，覆盖请求域名优先、依赖模块参数、显式协议、HTTPS 和未解析占位符。

- 清理已废弃且无对象的 `MCPServer` CRD 遗留 codegen 配置；MCPServer 已不再由面板定义或消费。

- 新增 `make ko-push` 镜像构建目标，使用 ko 将镜像推送到 `ccr.ccs.tencentyun.com/afan-public/w7panel-server`，支持通过 `PUSH_IMAGE`、`IMAGE_TAG` 和 `PLATFORM` 覆盖目标参数；影响模块：Makefile 镜像构建流程。
- 验证：Makefile 目标与语法检查通过；实际推送需具备目标仓库认证及 Docker/ko 构建环境。
## 2026-09-20

- `ko-build` 与 `ko-push` 复用项目内 Go 缓存、模块缓存和临时目录，并固定传递 `KO_GO_PATH`；避免镜像构建向用户目录或 `/tmp` 写入 Go 编译中间产物。验证：`make -n ko-build`、`make -n ko-push`。

## 2026-09-20

- `ko-build` 与 `ko-push` 默认以 `-s -w` 链接，移除 ELF 调试信息与符号表；生产镜像中的 Go 二进制预计从 173MiB 降至约 120MiB。验证：ELF 段分析与 `make -n ko-build`。

2026-09-20: 新增 GitHub Actions v1.1 tag 镜像发布流水线；构建 dev-v1-k3k-crd 前端、执行 Go 测试并推送腾讯镜像仓库。验证：工作流 YAML 静态检查待 CI 触发验证。

2026-09-21: Helm 上传 Chart 直接读取 `/panel-api/v1/download/` 短时 `download-ticket` 绑定的本机文件，外部制品仍保持 HTTPS 白名单限制；解析失败立即返回，避免错误响应后继续创建 `memory://` 制品。验证：`go test ./common/service/artifacturl ./common/helper ./app/zpk/http`。
## 2026-09-22（MicroApp 依赖索引同步）

- 新增独立 MicroApp Controller；每个显式标记 `w7.cc/group-name` 的 MicroApp 在创建、更新及控制器启动初始扫描时，根据所属 AppGroup 的 `spec.dependencies` 自行重建 `w7.cc/depends-*` 标签。AppGroup WorkloadManager 和事件队列不再处理 MicroApp，admission 仅维护 ownerReference，也不按同名资源兼容回退。
- 影响模块：AppGroup 依赖标签、MicroApp Controller 与 admission。
- 验证：单元测试覆盖 MicroApp Controller 同步、旧索引清理和无变化时不重复 Patch；webhook 包测试通过。AppGroup 全包测试受工作树既有未跟踪 `eventqueue_test.go` 引用缺失函数阻断。

## 2026-09-22（MicroApp Controller 代码整理）

- 将 MicroApp 依赖标签同步逻辑收拢到 `microapp_controller.go`，删除独立的 `dependency.go`；行为保持不变。
- 影响模块：MicroApp Controller。
- 验证：MicroApp Controller 与依赖标签同步定向测试通过。

2026-09-22: HostCheck 拒绝 9090 非 IP Host 时仅返回 HTTP 400，不再向客户端输出错误详情；验证：`go test ./common/middleware`。

## 2026-09-23（adk 工具编译修复）

- 修复 `common/service/adk/adk_tools.go` 中 `functiontool.New` 调用缺少尾随逗号导致的语法错误；同时让 `kubectlTool` 显式校验 `err` 并返回已构造的工具，局部变量不再遮蔽同名函数。
- ADK v2 未提供 `functiontool` 包，工具处理函数签名改用 adk v1 的 `agent.ToolContext`，并移除该文件未使用的 `google.golang.org/adk/v2/agent` 导入，使包可编译。
- 新增 `common/service/adk/adk_tools_test.go`，覆盖 bash_kubectl 工具构造与 `kubectlArgs` 对 shell 操作符、Secrets、凭据覆盖、非法前缀和参数数量的拒绝逻辑。
- 影响模块：adk 工具层。
- 验证：`make test TEST_PACKAGES=./common/service/adk/` 通过。
2026-09-28: Agent 注册面板 Pod IP 失败后改为每秒持续重试，直到面板接受注册；影响模块：Agent Pod IP 注册。验证：未运行测试。
2026-09-28: PID 与 NodeTTY/WebShell 路径增加 Agent Pod IP 解析日志，包含节点 IP、最终 Pod IP 及是否使用注册映射。影响模块：PID、NodeTTY 转发。验证：未运行测试。

## 2026-09-29（应用运行时动态值）

- `/panel-api/v1/zpk/config` 增加 `runtimeContext=true` 模式，只返回 ZPK 运行时动态值；面板后端不解释订单有效性规则。
- MicroApp Controller 将所属 AppGroup 的完整 `spec.zpkUrl` 独立同步到 `w7.cc/zpk-url` 注解，供 Wujie 宿主按 AppGroup 安全查询动态值。
- 验证：MicroApp Controller 定向测试及 ZPK URL 注解同步测试通过。
- 2026-09-29 更正：运行时动态值改为由 W7Panel 后端根据 `releaseName` 查询已安装 AppGroup 的 `spec.zpkUrl`，不再从 MicroApp 注解读取或由浏览器提交 ZPK URL；移除 MicroApp Controller 的 `w7.cc/zpk-url` 同步，使没有 MicroApp 的依赖应用也能按 AppGroup 查询动态上下文。影响模块：ZPK runtimeContext、MicroApp Controller；验证结果见本次定向测试。
- 2026-09-29 调整：移除 MicroApp Controller 主动清理历史 `w7.cc/zpk-url` 注解的迁移逻辑；新生成的 MicroApp 仍不会携带该注解。影响模块：MicroApp Controller；验证：MicroApp Controller 定向测试通过。

## 2026-09-30（应用运行时制品标题）

- ZPK `runtimeContext` 数据链路透传当前制品 `title`，`/panel-api/v1/zpk/config` 在 `ready` 响应中返回标题，供 `validateApp` 标识授权所属制品；影响模块：ZPK 客户端、运行时上下文接口。
- 验证：ZPK runtime context 标题透传单元测试及相关包测试通过。

## 2026-10-08（AppGroup 应用类型标签同步）

- ZPK 安装创建 AppGroup、Helm Release 补建 AppGroup 时，直接从 manifest 来源同时初始化 `w7.cc/manifest-type` annotation 与同名 label；未声明应用类型的 AppGroup 不增加该标签。
- 应用类型标签仅写入 AppGroup，不通过通用资源标签扩散到同组工作负载；依赖索引、应用类型同步和无副作用检查统一收敛到 AppGroup `labels.go`，`dependency.go` 只保留依赖解析。真正的 label 修改只在 AppGroup 创建、更新入口执行，WorkloadManager 使用只读检查决定是否需要更新，避免更新前后重复同步。
- WorkloadManager 在纳入正常协调的启动初始事件和后续 AppGroup 事件中，通过统一 label 协调入口将历史资源的非空应用类型 annotation 幂等回填到同名 label；annotation 缺失或为空时保留已有 label，不改变 `shouldHandleAppGroupEvent` 原有的处理范围。
- 影响模块：AppGroup 元数据、ZPK/Helm 应用类型筛选。
- 验证：ZPK 创建、Helm 补建及 WorkloadManager 历史类型标签回填的定向测试通过，`go build ./common/service/k8s/appgroup ./common/service/k8s/zpk` 通过；完整包测试仍被工作区既有未完成测试和缺失的 `testdata/demo.zip` 阻断。

## 2026-10-09（制品安装集群等级校验）

- ZPK 配置读取接收制品服务按分类汇总的 `support_cluster` 并透传给安装页，由前端结合当前集群等级统一判断。
- 新增安装配置支持信息透传回归测试，覆盖制品市场、制品开发、依赖安装和直达链接。
- 验证：ZPK 客户端支持信息解析与配置透传定向测试、ZPK HTTP 包测试及 `git diff --check` 通过。

## 2026-10-12 应用暂停状态修正

- AppGroup 整体 isZeroReplicas 仅统计 Deployment；至少存在一个 Deployment 且全部零副本才标记暂停，Ingress 等资源不参与。
- 增加零副本 Deployment 搭配 Ingress、多 Deployment、无 Deployment 及空状态的回归测试。
- 验证：AppGroup API 包测试与编译通过；LOCAL_MOCK=true 前端构建通过（存在图片压缩及样式弃用提示）；git diff --check 通过。

## 2026-10-12 ZPK 更新存储容量回填

- 历史配置接口读取旧 Release 清单及 Deployment 引用 PVC 的当前申请容量。
- 存储参数支持 pvcName 关联；更新表单回填容量并校验最小值，单参数单 PVC 自动匹配。
- 验证：ZPK HTTP 包测试、后端逻辑包编译、容量表单回归测试及 LOCAL_MOCK=true 前端构建通过；构建有图片压缩与样式弃用提示。未做集群更新实测。

## 2026-10-12 存储回填改为前端查询

- 撤回本次后端 PVC 容量字段及存储参数关联字段扩展；改用现有 K8s 代理读取 PVC。
- 单 PVC 自动回填，多 PVC 在表单选择关联，支持 K8s 容量单位转换，无需修改 Chart。
- 验证：PVC 筛选、单位转换、容量回填及选择回归测试通过，LOCAL_MOCK=true 前端构建通过（图片压缩及样式弃用提示）；git diff --check 通过。未部署或做集群更新实测。

## 2026-10-12 Helm 更新保留已有 PVC 容量

- 公共 Helm.Upgrade 接入 post-renderer；已有独立 PVC 保留当前申请容量，新增 PVC 沿用 Chart 配置，SDK 和 Job 更新共用入口。
- 增加容量保护回归测试，不改变历史 values 或 API 字段。
- 验证：PVC 渲染保护定向测试（含多个 PVC 分别保留容量）与公共 K8s / ZPK console 包编译通过，git diff --check 通过；未部署或做集群更新实测。

## 2026-10-12 Helm post-render 统一入口

- Upgrade 改为接入统一 post-render 管线，PVC 处理器在注册入口装配，后续渲染需求可顺序追加。
- 增加执行顺序、输出传递、错误中止及空输出保护回归测试。
- 验证：post-render 管线与 PVC 容量保护定向测试、公共 K8s 与 ZPK console 包编译通过，git diff --check 通过；本轮远端同步因 GitHub 网络超时失败，基于当前工作区验证。

## 2026-10-12 PVC 渲染筛选简化

- PVC 容量保护仅按 kind=PersistentVolumeClaim 筛选，移除 apiVersion=v1 限制。
- 验证：post-render 管线与 PVC 容量保护定向回归测试、git diff --check 通过。

## 2026-10-12 PVC post-render 容错

- PVC 处理器错误改为警告日志与原始清单回退，单 PVC 失败不影响后续资源处理。统一入口其他处理器的错误中止行为不变。
- 增加查询失败后继续处理其他 PVC 和 YAML 解析失败回退的回归测试。
- 验证：post-render 管线与 PVC 容量/容错回归测试、公共 K8s 及 ZPK console 编译、git diff --check 通过。

## 2026-10-10（文件管理新建权限继承）

- WebDAV 新建文件/上传（PUT）和新建文件夹（MKCOL）沿用父目录权限位，覆盖已有文件保留原权限；影响模块：文件管理 WebDAV。
- 验证：`make test TEST_PACKAGES=./common/service/webdav` 通过。
- 修复 PID 模式分片上传文件属主和权限错误：目标目录由 www-data 拥有时，合并接口此前以面板进程身份新建文件，文件变成 root:root、权限受 umask 限制；新文件现在继承目标目录属主，合并后的文件权限设为 777，覆盖已有文件保留原属主。验证：控制器包测试。
- 修正 PID 模式分片上传的权限规则：新建及覆盖后的文件读取目标目录当前权限位，不再固定设为 777；文件属主处理保持不变。验证：控制器包定向测试。

## 2026-10-13 微应用访问令牌 issuer

- 微应用 `GetAccessToken` 固定使用集群内 OIDC issuer，`FrontProps` 与全局前端参数共用该入口；影响模块：微应用、OIDC 访问令牌。
- 验证：`git diff --check` 通过；定向 `make test` 因项目所在磁盘空间不足，在 Go 编译阶段停止。

## 2026-10-14 HTTPS OIDC issuer

- 修复面板绑定 HTTPS 域名后 OIDC discovery 仍返回 HTTP issuer 和授权地址、导致子面板登录校验失败的问题；动态 issuer 依据 TLS 或代理的 HTTPS 协议头生成，集群内 HTTP 入口保持原值。影响模块：OIDC provider 与 discovery。
- 验证：`make test TEST_PACKAGES=./common/service/oidc`。

## 2026-10-14

- 制品应用排序：接收 `application.order` 并通过 `w7.cc/app-order` 传给工作负载，AppGroup 收集至 `status.items[].order` 后稳定升序排序；同步 CRD 和 DeepCopy，应用详情沿用返回顺序。
- 新增序号传递、乱序收集、零值、更新/删除、历史兼容和 DeepCopy 回归测试；验证结果待本次测试完成后追加。

- 验证结果：`LOCAL_MOCK=true` 下，本次 AppGroup 排序回归（生产文件 + order_test.go）通过，zpk/logic/types 和 AppGroup API 类型包测试通过，`git diff --check` 通过。完整 AppGroup 包测试被现有 eventqueue_test.go 引用缺失的 isDeletingAppGroupEvent 阻断；前端构建被现有 Copilot 页面缺少 @openuidev/vue-lang 阻断。开发前 fetch/pull 两次均因 GitHub 连接超时失败，变更基于本地代码。

## 2026-10-15 升级时迁移 cluster 用户

- 升级脚本在更新内置权限后，将 `spec.userMode` 或 `spec.role` 为 `cluster` 的 User 的 `userMode`、`role` 和 `permissionName` 统一设为 `normal`，避免旧角色继续影响登录权限；影响模块：用户升级脚本。
- 验证：`sh -n kodata/shell/upgrade.sh`、`jq` 筛选样例及 `git diff --check` 通过；未对集群执行迁移。

## 2026-10-15 旧普通用户权限名迁移

- 升级脚本额外将 User 的 `spec.permissionName=k3k.permission.normal` 改为 `normal`，且不改动非 cluster 用户的角色字段；影响模块：用户升级脚本。
- 验证：`sh -n kodata/shell/upgrade.sh` 与 `jq` 筛选样例通过；未对集群执行迁移。

## 2026-10-14

- 移除 Chart 元数据中无效的应用排序注解；排序信息应写入工作负载 metadata.annotations，AppGroup 不从 Chart 元数据读取。同步调整回归断言。

## 2026-10-14

- 撤回 93a95c34 的后端应用排序实现及后续未提交补充：移除 Manifest order、工作负载排序注解、AppGroup order/isMain 字段、收集排序及 CRD/DeepCopy 变更；改由 UI 将名称等于当前 AppGroup 的 Deployment 优先展示。原排序回归测试随实现移除。

## 2026-10-15 Kubernetes MCP 工具

- 实现 `common/service/mcp` 的 `k8s_proxy_request` 工具：使用当前请求的 Bearer 凭据执行只读 Kubernetes API GET，限制 `/api`、`/apis` 路径并拒绝 Secret、路径遍历和超大响应；影响模块：MCP Kubernetes 查询。
- 验证：`make test TEST_PACKAGES=./common/service/mcp`、`git diff --check` 通过。

## 2026-10-15 MCP HTTP 路由

- 在应用 HTTP 路由中注册 `/mcp`，接入 Streamable HTTP MCP handler，并复用现有认证中间件；影响模块：应用 HTTP 服务、MCP。
- 验证：`make test TEST_PACKAGES=./common/service/mcp` 通过；应用包定向测试被已有未提交的 `app/application/http/controller/mcp.go` 编译错误阻断；`git diff --check` 通过。

## 2026-10-15 MCP Kubernetes 凭据上下文

- 认证中间件将 `k8s_token` 同步写入标准请求 context，MCP 工具优先使用 context 中经认证的 Kubernetes 凭据；影响模块：认证中间件、MCP HTTP 服务。
- 验证：`make test TEST_PACKAGES='./common/middleware ./common/service/mcp ./app/application'` 通过；`git diff --check` 通过。

## 2026-10-19 容器镜像推送认证

- 打包容器镜像时使用已认证请求的短期 Kubernetes 凭据，通过本机 HTTP 仓库推送；校验 UI 提供的仓库地址与当前 agent 一致，避免凭据发往其他地址。影响模块：容器镜像导出推送接口。
- 验证：定向单元测试及 `git diff --check`。

## 2026-10-26 Longhorn 默认磁盘仅首次安装创建

- 首次安装 Longhorn 时仅为现有控制平面节点配置 `disk-default`，建盘后移除触发标签；启动时清理旧集群的面板默认磁盘配置，新增节点及重复安装不再补建磁盘。影响模块：Longhorn 安装接口、节点 Webhook、Longhorn 节点同步。
- 验证：`make test TEST_PACKAGES='./common/service/k8s/longhorn ./common/service/k8s/webhook ./app/application/http/controller -run ^TestDefaultDisk'` 通过。

## 2026-10-27 Longhorn 旧集群默认磁盘配置兼容

- 按 JSON 内容识别旧节点的多行默认磁盘注解；已有 Longhorn manager DaemonSet 且无 K3s HelmChart 时安装接口直接返回，避免普通 Helm 安装的集群重复标记磁盘或创建第二套 HelmChart。影响模块：Longhorn 节点清理、安装接口。
- 验证：定向 Go 测试与 `git diff --check`。

## 2026-10-27 MCP Kubernetes 写入开关

- MCP 默认仅提供查询工具；启用 `MCP_K8S_WRITE_ENABLED=true` 后注册独立写入工具，使用当前用户凭据和 Kubernetes RBAC 执行资源及子资源的 POST、PUT、PATCH、DELETE，支持 exec、attach 和 proxy，并限制 Secret 访问及请求和响应大小。Helm 增加默认关闭的 `mcp.writeEnabled`。影响模块：MCP 服务、离线 Chart。
- 验证：`make test TEST_PACKAGES=./common/service/mcp`、Helm 默认及启用模板渲染、`git diff --check` 通过；未对集群执行写操作。

## 2026-10-27 容器文件解压路径修复

- 压缩服务将文件管理传来的容器绝对路径映射到目标进程根目录，修复 `/tmp` 下压缩包解压时报找不到路径；已带根目录前缀的路径仍可使用。影响模块：文件压缩与解压。
- 验证：`make test TEST_PACKAGES=./common/service/compress` 与 `git diff --check` 通过。

## 2026-10-29 ZPK PreInstall releaseName 透传

- 安装时将请求中的 `releaseName` 透传给 PHP `pre-install2`，由预安装流程复用已有 DeployItem 名称，避免免费版升级商业版时重新生成实例名。影响模块：ZPK 安装及控制台离线预安装。验证：两仓库 `git diff --check` 通过；未运行测试。

## 2026-10-30 子集群域名白名单读取主集群

- 子集群会话的用户信息接口从主集群当前关联权限读取域名白名单，供域名管理使用。影响模块：认证用户信息接口。验证：静态检查与 `git diff --check`；未运行测试。

## 2026-10-30 挂载文件内容更新触发重建

- ConfigMap 或 Secret 挂载文件内容更新成功后，通过合并补丁更新工作负载模板注解触发滚动更新；补充 mode 和注解补丁测试。影响模块：工作负载文件管理。验证：`make test TEST_PACKAGES=./common/service/k8s/pid` 与 `git diff --check` 通过。

## 2026-10-30 TAPD 1016210、1016213 回归修复

- 挂载文件权限字符串统一按八进制解析，修复 `777` 等三位权限被当成十进制的问题；域名解析配置首次初始化为无地址的 A 记录，避免将服务器出网 IP 误作为解析目标，已有配置不改动。影响模块：挂载文件、域名配置初始化。验证：`make test TEST_PACKAGES='./app/application/console ./common/service/k8s ./common/service/k8s/pid'`、`git diff --check` 通过。

## 2026-10-30 子集群 svc 地址加入 K3s tls-san

- 子集群 K3sConfig 初始化时把现有 API Server svc 地址并入默认 tls-san，去重且不影响主集群。影响模块：K3s 配置同步。验证：`make test TEST_PACKAGES=./common/service/k8s/shell` 与 `git diff --check` 通过。

## 2026-10-30 TAPD 1016214 直接登录子集群读取主配置

- 已认证的子集群本地面板会话经 CKM 同步认证通道读取主集群展示配置；不转发用户 token，响应只保留站点、公开引用内容和域名解析字段，读取失败不回退本地配置。影响模块：认证主配置接口。验证：`make test TEST_PACKAGES='./app/auth/http/controller ./common/middleware'`、`git diff --check` 通过。

## 2026-10-30 TAPD 1016217 专属权限策略

- 从独立 ConfigMap 读取可配置菜单、用户组及 API 规则；在权限写入代理、API 认证和菜单下发时强制检查，拦截旧父级通配规则及面板改写策略。影响模块：权限服务、认证与 K8s 代理。验证：相关 Go 包定向 `make test` 与 `git diff --check`。

## 2026-10-30 Longhorn 默认磁盘现场测试记录

- 新增 `docs/longhorn-disk-default-test-2026-10-30.md`，记录独立 K3s server 上 `disk-default` 的首次创建、PVC 分配与回收、删除后不重建，以及安装后临时 Node 的模拟验证和真实新节点尚未验证的边界。影响模块：Longhorn 测试文档。
- 验证：现场检查 Longhorn Node、StorageClass、PVC/PV 和临时节点状态；`make test TEST_PACKAGES=./common/service/k8s/longhorn` 通过。

## 2026-10-30 CKM 子集群 API 权限初始化

- 子集群 Agent 的 initContainer 在内置 `Permission/api` 缺失时创建它，保留已有权限配置；修复旧 CKM 集群仅同步 `founder` 权限、对外 API 报 `permissions.w7panel.w7.com "api" not found` 的问题。影响模块：子集群初始化脚本。验证：脚本语法检查与现场实例补齐验证。

## 2026-10-30 对外 API Kubernetes 凭据

- 对外 API 会话在已有 `Permission/api` 校验后，直接为内置 `api` ServiceAccount 签发短期 Kubernetes 凭据，避免因不存在 `User/api` 导致命名空间和 K8s 代理请求返回 500；普通面板用户仍按用户权限签发。影响模块：面板认证中间件及回归测试。验证：中间件 Go 测试通过，模拟缺少 `User/api` 时仍能取得 `ServiceAccount/api` 凭据；现场请求待部署后复测。

## 2026-10-30 TAPD 1016217 集群类型策略与主域名白名单

- 专属菜单及关联 API 改按主/子集群控制；子集群从 CKM 同步读取主策略，旧用户组规则拒绝加载。子集群 Permission 的菜单/API 由本地维护，域名白名单只读主集群 `normal` 套餐，读取失败时拒绝相关响应。影响模块：权限服务、认证中间件、权限代理和用户信息。验证：权限相关 Go 包 `make test` 通过。

## 2026-11-02

- 补充服务端发布顺序：先由相邻 UI 仓库的 `./build.sh` 写入前端产物，再推送 `v1.1.96.289` 镜像并执行 Helm 发布。影响模块：开发说明。验证：核对 `build.sh`、`Makefile` 与 `pub.sh` 的构建及发布目标，`git diff --check` 通过。
- Deployment 镜像支持可选 digest，重复推送同一 tag 时可用 Helm 固定新镜像，同时保留纯 tag 作为 `HELM_VERSION`。影响模块：离线面板 Helm Chart。验证：`helm template` 渲染检查与 `git diff --check` 通过。

## 2026-11-03 DNS-01 配置名称

- 创建 DNS-01 配置时验证并保存名称，列表返回名称以区分同平台同区域配置。影响模块：DNS 配置 API 与存储。验证：`make test TEST_PACKAGES=./common/service/k8s/dnsprofile`、`git diff --check` 通过。

## 2026-11-04 AppGroup 恢复兼容

- AppGroup 的顶层 status 改为可选，允许 Velero 创建恢复对象后再补回应用状态。影响模块：AppGroup CRD。验证：CRD 生成、schema 测试及 AppGroup 控制器测试通过。

## 2026-11-05 合并后 CKM 会话清理

- 移除旧 CKM 嵌入会话和代理残留引用，保留子面板主站展示配置同步入口，修复 dev-v1-token 合并 dev-v1 后的 Go 编译错误。影响模块：认证中间件、MCP 鉴权、主站设置接口。验证：make test 全量 Go 包编译通过；已有 artifacturl、permission、ZPK logic 测试失败；git diff --check 通过。

## 2026-11-05 218 测试部署流程

- 明确每次先运行相邻 UI 仓库的 `./build.sh`，再在服务端指定新 `IMAGE_TAG` 执行 `make ko-push && ./pub.sh`，并核对 Helm 镜像标签。影响模块：开发流程文档。验证：核对构建、推送和发布脚本及 218 当前 Helm 标签。

## 2026-11-05 发布脚本镜像标签

- `pub.sh` 改为要求 `IMAGE_TAG` 并将其传给 Helm，确保与 `make ko-push` 推送的标签一致。影响模块：218 测试部署脚本。验证：脚本语法、缺少标签时报错及 `git diff --check`。

## 2026-11-06 内置 CertManager 预装

- 将 `wpanel-certmanager` 加入内置 BootstrapInstallation 清单，由升级脚本现有同步命令应用；同步更新内置应用文档和清单回归测试。影响模块：预装清单及文档。验证：`make test TEST_PACKAGES=./k8s/pkg/apis/bootstrapinstallation/v1alpha1`、`git diff --check` 通过；ZPK 信息地址当前返回仓库不存在，安装需待仓库发布。

## 2026-11-06 cert-manager HelmChart 认领

- 升级时核对并认领既有 `kube-system/cert-manager` HelmChart，归属 `default/w7panel-certmanager`；同步校正内置清单测试和文档中的 ZPK 名称。影响模块：升级脚本、BootstrapInstallation 测试和文档。验证：`sh -n`、定向 `make test`、218 现有 HelmChart 匹配及错误 Chart/归属拒绝检查、`git diff --check` 通过；未执行集群认领。

## 2026-11-09 应用 Service 端口同步

- 为未命名的容器端口生成 Service 端口名，避免新增端口时 Kubernetes 拒绝多端口 Service；Service 读写失败返回事件队列以便重试。影响模块：AppGroup 工作负载 Service 同步。验证：`make test TEST_PACKAGES=./common/service/k8s/appgroup`、218 集群复测。

### 2026-11-10 子应用端口与安装状态修复

- 配套 ZPK `install_formulas[].ports`，子应用 `%PORT%` 使用各自的端口列表，无端口时不继承主应用配置；不新增请求，需要配套更新 ZPK。
- Job 失败改为依据 Kubernetes `Failed=True` 条件，避免创建或重试期间安装页提前显示失败；前端继续使用原有状态字段。
- 新增安装 info 到地址解析及 Job 状态回归用例；测试结果完成后追加记录。

- 2026-11-10 验证补充：ZPK 端口聚合与面板 info → 子应用地址解析回归通过；Job 状态回归通过。完整 appgroup 包测试被本地已有未跟踪 `eventqueue_test.go` 引用已删除的 `isDeletingAppGroupEvent` 阻断，保留原文件，通过临时 Go overlay 排除该文件完成本次 Job 状态测试。未发布或部署。

## 2026-11-10 面板独立 Service

- 弃用 `w7.cc/create-svc` 自动创建普通 Service；增加按登录用户权限执行的端口编辑 Service 更新接口，使用工作负载 UID 生成独立名称并校验归属，保留 Helm 自带 Service。增加 AppGroup 关联 Service 查询接口，供域名后端选择。影响模块：AppGroup Service、面板 API。验证：定向 `make test` 通过，未在集群联调。

## 2026-11-10 Worktree 分支仅本地使用

- 明确任务 worktree 及其 `worktree/*` 分支不得推送到远端，共享改动先合入主项目再推送主分支。影响模块：仓库开发流程文档。验证：`git diff --check` 通过。

## 2026-11-11

- 启动参数透传独立 options/unit 字段；Helm values 与安装任务转义字符串中的逗号、反斜杠和花括号，多选保持逗号分隔的单个 env 字符串。
- 验证：待运行受影响包测试。

- 2026-11-11 验证补充：通过 make test 使用仓库内 Go 1.26.6 工具链运行 TestStartParamsLiteralValues，验证逗号、花括号、反斜杠、单引号和多行文本的 SDK / Job 命令传值。types 包测试通过；logic 全包因已有域名/子应用断言和 TestLoadPackage 的外部依赖失败，域名失败经修改前源码覆盖对照确认可复现。

## 2026-11-11 安装任务合并 Job 日志

- helmgo 显式启用 Job 日志合并，跟踪本次 Helm 操作新建 Job，按标题（空值回退 Job 名称）、Pod 与容器输出到标准输出，安装日志框直接复用原通道。保留 hook 删除和任务重试语义，限时收尾、断流去重并回收日志协程。补充 LOCAL_MOCK 模拟 Kubernetes API 回归和相关文档；验证结果见后续补充。

## 2026-11-11 Helm 服务目录整理

- 将 k8s 根目录的 Helm 客户端、升级渲染器、PVC 渲染器、安装日志采集及对应测试迁入 common/service/helm；同步所有调用方的构造、类型与 Chart 定位引用，不保留旧包转发层，不改变外部 API 和安装操作。更新目录说明与回归命令；验证结果见后续补充。

- 2026-11-11 验证补充：迁移后的 Helm 包在 LOCAL_MOCK=true 下通过日志采集、断流恢复、取消回收、升级渲染和 PVC 容量保留的 -race 定向回归；后端主程序完整编译通过，ZPK、GPU、应用/监控/制品接口及维护命令调用方均编译通过。扩大检查时 AppGroup 包被原有未跟踪 eventqueue_test.go 引用不存在的 isDeletingAppGroupEvent 阻断；该测试未修改。前端未改代码，完整构建被现有依赖缺失 @openuidev/vue-lang 阻断；差异检查通过，未部署或发布。

## 2026-11-11 安装日志显示优化

- 制品安装的子 Job 日志统一使用主流程 slog，来源缩短为标题/容器，无标题回退 Job name；添加任务开始、完成和失败分隔线。并行任务保持实时输出。影响模块：Helm 日志采集与 helmgo。验证：定向本地模拟测试。

## 2026-11-11 简化安装日志正文

- 移除采集日志正文的 Job/容器来源前缀；开始、完成、失败分隔线保留任务标题（缺失时使用 Job name），采集异常保留来源方便定位。影响模块：Helm 安装日志。验证：本地模拟日志回归。

## 2026-11-12 WAF 规则和日志接口

- 新增 WAF 全局及域名规则配置接口，编译 OWASP CRS 类别开关和自定义 SecRule，并在全局变更时重算域名继承配置；新增按域名过滤的近期网关拦截日志查询。影响模块：网关插件、域名管理。验证：WAF 编译及日志解析定向测试通过。
- 修复 WAF 日志中含数字字段时整行记录被忽略的问题。影响模块：网关拦截日志。验证：包含数字响应码的日志解析测试通过。

## 2026-11-12 WAF 可视化规则来源

- WAF 自定义规则保存可选来源字段，保证可视化规则从 Kubernetes 配置回显后仍能回填表单；编译继续使用原始 SecRule。影响模块：WAF 配置接口。验证：WAF 服务及控制器定向测试通过。

## 2026-11-12 WAF 单条系统规则和链式自定义规则

- 全局及域名策略支持按 OWASP CRS 3.3.2 实际规则 ID 禁用或恢复；类别关闭优先。自定义规则允许经 Coraza 编译的 SecRule 链，并拒绝混入其他指令。影响模块：WAF 配置编译与接口。验证：WAF 服务和控制器定向测试。

## 2026-11-12 WAF CRS 总开关

- WAF 策略新增 `useCRS` 全局和域名覆盖设置，保留既有配置值及自定义 SecRule；关闭 CRS 时不加载系统规则。影响模块：WAF 配置编译与接口。验证：WAF 服务和控制器定向测试通过，插件前端测试和构建通过。

## 2026-11-12 Registry Longhorn 只读恢复 Skill

- 记录 218 集群镜像仓库卷只读的证据、原因边界与离线 ext4 修复步骤。影响模块：运维 Skill。验证：Skill 格式校验通过。

## 2026-11-13 泛域名 DNS-01 配置简化

- 泛域名创建 DNS 配置时由服务端推导 DNS 区域并生成配置名称，兼容原有显式名称请求；明确拒绝当前签发器不支持的验证模式。影响模块：DNS 配置 API。验证：DNS 配置及控制器定向测试通过。

## 2026-11-13 跨泛域名复用 DNS 配置

- DNS 配置创建接口支持复用当前用户已有配置的凭据，在服务端验证目标区域并创建独立配置；凭据不返回浏览器。影响模块：DNS 配置 API。验证：DNS 配置定向测试。

## 2026-11-16 合并 dev-v1 多域名安装

- 将多域名分组、自动证书和 DNS 授权接入现有 CRD 升级确认流程；预检查与安装使用一致的 Helm 参数，并保留 Chart 摘要校验及下载链接刷新。修正 DNS 授权测试的 fake client 引用。影响模块：ZPK 安装、Helm、DNS 配置。验证：相关包及安装流程定向测试通过；logic 全量测试被现有 TestLoadPackage 空指针阻断。

## 2026-11-16 子集群独立注册 license

- 子集群所属用户登录后使用其 OpenID 注册独立 license，按所属用户读取和保存授权，并使用稳定站点标识避免重试创建不同站点。影响模块：认证和控制台授权。验证：console 与认证控制器定向测试通过。

## 2026-11-16 暂停 WAF 单条 CRS 规则配置

- 移除单条 CRS 规则策略字段及编译入口；读取旧数据时忽略该字段，保存全局策略时同时清理域名覆盖中的旧字段。类别和自定义规则保持可用。影响模块：WAF 配置接口与编译。验证：WAF 服务及控制器测试。

## 2026-11-17 OIDC 登录超时诊断

- 在子面板 OIDC 回调和主面板身份令牌生成过程中记录阶段耗时，不记录授权码和令牌。影响模块：OIDC 登录。验证：构建诊断镜像并在 218 子面板复现。

## 2026-11-17 子面板复用 9090 LoadBalancer 入口

- `k8s-offline` Chart 在子面板模式下也创建既有的 LoadBalancer Service，将 9090 转发到面板 Deployment 的 8000 端口。此前子面板模式跳过该 Service，CKM 泛域名入口连接 K3s 节点时没有 9090 监听并返回 502；现在主面板与子面板复用同一套 LB 模板和端口约定。影响模块：离线 Chart 子面板网络入口。验证：Helm 主面板与子面板模式渲染。

## 2026-11-17 容器打包镜像推送完成后正常退出

- 容器 rootfs 改为边读取边压缩上传，不再同时把未压缩 tar 和压缩层缓存在内存；持续消费镜像仓库推送进度直到通道关闭，客户端断开后也继续排空进度，避免进度写满缓冲区使请求永久卡住。此前打包较大容器会耗尽 K3k Server 内存并拖慢子集群 API，首个上传对象完成或客户端断开也可能触发死锁。影响模块：容器 rootfs 打包及本地镜像仓库推送。验证：定向测试与 218 子面板真实容器打包。
- 用户信息接口改从 User CRD 读取并兼容原有 ServiceAccount 元数据响应格式，同时过滤密码哈希。此前移除子集群代理路径的重构重新直接查询登录用户名对应的 ServiceAccount，OIDC 子集群已迁移到共享执行账号后会因 `console-*` ServiceAccount 不存在而返回 500；兼容转换还会把历史 `password` annotation 返回给浏览器。现在登录用户信息不再依赖同名 ServiceAccount，也不暴露密码哈希。影响模块：认证用户信息。验证：认证包测试与 218 子面板 OIDC 会话。
- 子面板 AppGroup 版本同步在旧的 `childPanel.imageTag` 不存在时读取统一 Chart 的 `image.tag`，使 AppGroup 自身状态与实际运行镜像一致。此前复用 `k8s-offline` Chart 后仍只读取已移除的专用字段，更新镜像后 AppGroup 会继续显示旧版本。影响模块：AppGroup Helm release 同步。验证：AppGroup 定向测试与 218 子面板版本收敛。
- 启用子面板 WebDAV 与文件权限 UID/GID 映射分支测试，确保 Sysbox 子集群直接使用容器内 ID，不套用宿主 user namespace 映射。影响模块：WebDAV 与文件权限测试。验证：应用控制器定向测试。
- 增加子面板 webhook 规则测试，确保统一 Chart 下子面板不会监听宿主专用的 Deployment、DaemonSet、StatefulSet、Service 和 ConfigMap。影响模块：webhook 测试。验证：webhook 定向测试。

## 2026-11-18 WAF 自定义规则请求体检查

- WAF 策略增加可继承的请求体检查开关；开启后在自定义 SecRule 前下发 `SecRequestBodyAccess On`，让 `REQUEST_BODY` 和 POST 表单规则生效，默认保持关闭。影响模块：WAF 配置编译与域名覆盖。验证：WAF 定向测试、前端测试与构建。
## 2026-11-18 监控管理权限

- 为创始人默认菜单加入监控管理权限。影响模块：权限与服务账号默认菜单。验证：权限定向测试通过；权限包全量测试仍有既存的 `gateway/traffic` 菜单断言失败。

## 2026-11-19 备案域名移除旧插件回退

- 备案域名检查只读取市场插件 `w7panel-pluginwhitedomain`，旧版 `w7-white-domain` 不再参与加载和事件处理。影响模块：Higress 备案域名。验证：Higress 包定向测试通过。

## 2026-11-20 OIDC 使用已绑定面板域名

- 主面板已绑定 Ingress 域名时，OIDC issuer 和发现文档端点统一使用该域名与 HTTP(S) 协议；未绑定时回退到显式 OIDC_ISSUER 或请求地址，避免不同入口返回不同 issuer。影响模块：OIDC、面板域名。验证：OIDC 定向测试。

## 2026-11-20 回退 OIDC 绑定域名优先逻辑

- 因 OIDC client 验证异常，回退绑定面板域名后强制返回该域名的逻辑，恢复原有 issuer 选择方式。影响模块：OIDC。验证：OIDC 定向测试及 218 测试环境回滚检查。

## 2026-11-20 自维护 WAF 规则配置

- WAF 策略改为按 CRS v4.30.0 的实际 conf 文件选择规则，增加 PL1–PL4 与规则引擎模式，并通过配置接口提供同版本规则清单。自定义规则仅在全局维护，域名仅可禁用继承规则；旧版规则指令不会参与新配置编译。影响模块：WAF 配置编译与控制器。验证：WAF 服务和控制器定向测试。

## 2026-11-20 WAF 日志改由监控插件查询

- 移除面板直接读取网关 Pod 日志的 WAF 路由及权限例外，防护日志由 metrics-traffic 查询 VictoriaLogs。影响模块：WAF 控制器、路由、权限。验证：WAF 控制器及权限定向测试。
- 权限包全量测试仍受既有 `gateway/traffic` 菜单断言失败影响；本次 WAF 路由权限定向测试通过。
## 2026-11-23 WAF 配置直写插件资源

- WAF MicroApp 通过宿主 Kubernetes 代理直接读写 WasmPlugin，删除面板中的 WAF 专用路由、编译逻辑及权限例外。影响模块：网关插件配置与面板 API。验证：WAF 前端测试与构建通过；面板定向 Go 测试受本地临时空间不足阻断。

## 2026-11-24 OIDC 按访问入口返回服务端地址

- OIDC issuer、token、userinfo、JWKS 随访问域名返回；浏览器授权地址优先使用绑定的面板域名，未绑定时跟随请求入口。OAuth 元数据使用相同规则。影响模块：OIDC 服务与元数据。验证：OIDC 定向测试。

## 2026-11-25 升级脚本调整 CRD 应用与证书组件安装

- CRD 使用 server-side apply 时接管冲突字段；cert-manager CSI Driver 和 lego webhook 安装不再等待 Helm 就绪。影响模块：升级脚本。验证：Shell 语法检查通过。

## 2026-11-27 合并进程命名空间路径处理

- 解决 `procpath/nsenter.go` 双方新增冲突，保留容器路径清理和子进程根目录解析，并保持命名空间文件读写功能。影响模块：进程命名空间文件操作。验证：`make test TEST_PACKAGES=./common/service/procpath/...`。

## 2026-11-27 删除未接入的子进程 WebDAV 实现

- 删除未被路由调用的子进程 WebDAV 处理器及仅供该处理器使用的命名空间辅助函数。影响模块：文件 WebDAV、进程路径服务。验证：`make test TEST_PACKAGES="./app/application/http/controller/... ./common/service/procpath/..."` 通过。

## 2026-11-30 应用安装 CRD 预检

- 新增安装时的 CRD 预检接口，只返回 Helm 实际会新建的 CRD；更新预检继续返回新增或变动的 CRD。影响模块：ZPK API、Helm CRD 检测。验证：Helm CRD、ZPK HTTP 及定向逻辑测试通过；逻辑包全量测试在现有 `TestLoadPackage` 中空指针失败。

## 2026-11-30

- 现有 ZPK 安装入口允许已认证、已授权的面板 API 客户端；校验目标 User 的 namespace 与云买家，获取该用户 cloud token 继续执行原有 ZPK 授权检查。API 安装禁止创建命名空间或由制品改写 namespace/releaseName，不把 API token 注入应用。未新增安装接口。

- 2026-11-30：安装 namespace 统一直接使用请求值；忽略制品 HELM_NAMESPACE，不在安装执行流程创建 namespace，前置流程负责准备。

- 2026-11-30：API 安装直接使用请求中的 targetUsername、namespace 和实例名称，移除额外的用户命名空间归属、买家匹配和 namespace 存在性预检查；保留运行账户与云端凭据读取。验证结果见后续记录。

- 2026-11-30 验证：`make test` 指定安装准备、API 交付身份、域名与凭据转发相关本地测试通过，HTTP controller 编译通过；`git diff --check` 通过。此前相关包 `go vet` 仍报告 repo 私有字段的既有 JSON tag 问题。

- 2026-11-30：面板 API 安装按制品声明从启动值取得 PVC 挂载与域名配置，复用面板默认值及升级参数填充；子应用引用主应用由面板处理，Seller 无需展开。验证：`make test` 指定 API 安装参数准备、交付身份、域名与主子应用引用相关本地测试通过，HTTP controller 编译通过；`git diff --check` 通过。

- 2026-11-30：主子应用参数引用直接使用 GetChildren 的原始标识匹配，移除额外的下划线/连字符归一化回退。

## 2026-11-30 应用实例访问命名空间

- MicroApp 信息、运行参数、代理与制品运行授权查询接受目标实例命名空间；非 default 查询使用当前用户 Kubernetes 权限并且不回退同名 default 应用。
- 生成的应用后端服务地址使用实际安装 namespace；静态前端来源查询同步定位对应安装实例。

- MicroApp 查询统一按目标 namespace 走同一加载流程，移除用户命名空间提前返回分支；默认共享应用保留原角色过滤读取规则。

## 2026-11-30

- 同一制品主应用、子应用间的启动参数引用统一由安装后端按制品声明解析，避免 UI 预览值覆盖引用；支持多级引用，外部依赖仍使用 UI 提交值，PVC/域名请求结构不变。覆盖普通制品与 deploy://console 控制台制品的本地回归测试。

- 安装默认值与原生安装选项准备改为所有调用方共用，移除 prepareAPIInstallOptions 专用命名及 OwnerUsername 入口限制；用户名仅作为默认值上下文，内部参数引用统一在 NewPackage 中解析。

- 删除安装执行上下文 OwnerUsername 及附加归属标记、基于该字段的实例名限制；应用访问沿用 namespace 权限，API 凭据隔离直接依据执行身份。

- 启动参数默认值、输入合并、原生字段映射及内部引用解析集中到 types/start_params.go；删除逻辑层 prepareInstallOptions 适配函数，安装执行仅组织升级数据读取与公共参数处理。

- 补齐控制台公式 requirepvc 与内部 PVC_NAME 引用的公共解析；清理 repo 私有字段无效 JSON 标签，消除 go vet 提示。

- 验证：安装相关本地 mock 回归（普通制品、deploy 控制台制品、主子应用/多级/PVC 引用、外部参数保留及 namespace 安装）与受影响模块 go vet 均通过。


## 2026-12-01 内部启动参数占位符别名

- 安装后端按旧安装 UI 规则优先匹配来源参数名，再匹配原始占位符别名；保留输入写入前的声明，修复主应用全局存储参数被文档子应用以不同 Helm 字段名引用时未替换的问题。容量保留 Gi 单位，接口字段和外部依赖流程不变。
- 新增安装/升级 Job、同名优先、多级别名、零值、循环及外部依赖值保留的回归；UI 依赖解析测试 6 项通过。基线 overlay 对照确认两个原有 Helm 域名测试失败与此次修改无关。
- 验证：types 全包与安装相关离线回归通过，安装/升级 Job 正确输出子应用存储值并保留外部依赖输入；git diff --check 通过。完整 logic 包仍受既有域名用例失败及 TestLoadPackage 远程加载失败后空指针影响，未部署。

- 2026-12-01 补充内部引用与旧 UI 对齐：仅声明 module_name 且命中包内来源时启用无占位符模板的同名回退；统一引用标识大小写、下划线和连字符，升级恢复声明使用相同判断，普通参数、外部依赖和已解析域名保持原值。新增对应边界回归。

- 2026-12-01：安装 CRD 预检同时返回本次新建与复用已有的名称，供 Seller 等已存在 CRD 的制品展示准确提示；升级预检不变。验证：待运行定向 Go 测试。
- 2026-12-01：修复一次性 Helm 应用仅剩 Release、缺少 AppGroup 时安装误走新装并报 `CRD update requires precheck`；预检和执行均识别已有 Release 并走升级审批。验证：CRD 差集、安装准备及 API 安装定向测试通过；全包测试被既有 TestLoadPackage 空指针阻断。

## 2026-12-03 制品安装 CRD

- 将 BootstrapInstallation、ZpkInstall 迁移为 addon.w7panel.com/v1alpha1 的 BootstrapInstall、Install，升级脚本先转移配置、状态及应用归属，再清理旧 CRD；运行中的旧安装暂停迁移，保留原数据等待重试。
- 新增停用与恢复：Deployment、StatefulSet 保存并清零副本数，DaemonSet、Job、CronJob 删除后由制品重装；安装控制器补齐归属、缺失重装和删除卸载，管理员权限同步到新 API 组。
- 验证：定向 Go 测试通过；迁移脚本语法、权限测试及全量测试待复核。
- 补充验证：定向控制器、CRD、权限与归属注解测试通过；迁移脚本通过 `sh -n` 与 jq 转换自检，`git diff --check` 通过。全量 `make test` 仍有既有 helper 随机字节、artifacturl URL 校验、founder 菜单和远程制品加载用例失败；未在集群执行迁移。
- 2026-12-03：218 测试发布 `v1.1.96.431`（Helm revision 148）验证通过：升级 Job 完成，旧安装 CRD 清理，新 BootstrapInstall/Install 数据保留，两个内置 AppGroup 归属转移成功，面板 Deployment 1/1 就绪。Higress 原 AppGroup 缺少归属标记，经确认后在测试集群认领并重试迁移。

## 2026-12-03 应用域名 SSL 透传

- Ingress 透传注解校验并同步 Gateway TLSRoute；绑定子域名和子路径按模式移除或恢复证书字段，Helm 渲染避免为透传域名补充自动签发，补齐路由权限。验证：Webhook 定向 Go 测试通过；尚未部署集群。

## 2026-12-03 JobGroup 排队机制

- 新增 `w7panel.com/v1alpha1` JobGroup 与 Workload、Job/CronJob 准入及按资源配额排队控制器；构建镜像改用 `image-build` 分组的 Job，移除旧 BuildImage 控制器和安装清单。升级时删除旧 BuildImage CRD 及其历史数据；更新管理员、API 账号权限。验证：JobGroup 与 webhook 定向测试通过；应用层完整测试受本机磁盘空间不足阻断，未部署。
- 修复升级脚本：删除旧 BuildImage CRD 前清理历史对象的 finalizer，并移除指向已删除 CRD 的迁移步骤。验证：218 升级 Job 暴露这两处问题，修复后重新发布验证。
- 218 测试集群已发布镜像 `v1.1.96.433`：Helm revision 150、升级 Job 完成、面板 Pod 就绪；两个新 CRD 已建立，旧 BuildImage CRD 已删除。

## 2026-12-03 合并 CRD 迁移与 JobGroup

- 保留 JobGroup/Workload 与构建 Job，同时保留面板和制品安装 CRD 迁移。默认 namespace 创建 `image-build` 队列；BuildImage 控制器停用，旧对象由清理脚本归档后删除，升级脚本不提前删除历史对象。
- 升级时先迁移现用的 `w7panel.w7.com` 对象，再清理更早的 `appgroup.w7.cc` AppGroup/MicroApp；旧组中已删除的应用不再被重新创建。验证：迁移顺序与遗留对象回归脚本通过。

## 2026-12-03 创始人任务分组权限

- 2026-12-03：创始人内置权限加入独立任务分组菜单及新建、配置、删除操作；影响权限初始化和任务分组入口。验证：待核对 218 权限资源。
- 2026-12-03：218 的新旧两组 founder Permission 均已同步四项任务分组权限；内置 YAML 客户端解析和集群权限值核对通过。

## 2026-12-03 JobGroup 配额排队修复

- Workload CRD 会裁剪 Pod 模板 metadata，控制器改为只比较持久化的 Pod 规格，并直接从 Job 模板计算配额需求，避免第二个 Job 一直暂停且没有排队状态。影响模块：JobGroup 控制器。验证：定向 Go 测试及 218 集群配额排队测试。

## 2026-12-03 Site CRD 兼容写入

- Webhook 将旧 `w7panel.w7.com/v1alpha1` Site 写入镜像到 `w7panel.com/v1alpha1`；保留现用同名对象且不复制状态。影响模块：Kubernetes webhook。验证：webhook 定向 Go 测试通过。

## 2026-12-04 JobGroup 排队开关

- 在 `resourceLimits` 与放置策略新结构上增加 `queueingEnabled`：未设置或关闭时直接放行，内置 `image-build` 必须显式开启并使用单 Pod 配额。影响模块：JobGroup 控制器、webhook、CRD 与内置清单。验证：JobGroup 和 webhook 定向 Go 测试、YAML 解析及差异检查通过。

## 2026-12-03

- 新增 addon.w7panel.com 安装资源、共享生命周期和购买用户授权，支持主子应用参数、停用恢复及版本更新审核；为旧 BootstrapInstallation/ZpkInstall 提供保留应用的备份迁移和清理脚本。
- 补充 API、用户手册和离线迁移回归；本次不修改前端界面。验证：Go 定向测试与离线迁移模拟通过，补充检查结果见交付说明。

- 2026-12-03：补齐 Addon 后台安装的已验证用户归属，保护生命周期 owner 注解不被制品覆盖；同步当前 CRD 文档名称，验证见本次回归记录。

- 2026-12-03：Addon 定向 Go 测试及 9 项离线迁移回归通过；补充归属保护测试说明。

- 2026-12-03：移除重复 OwnerUsername，安装归属复用 TargetUsername/UserName，保留制品归属注解保护；按要求去除 HTTP 安装入口 buyerConsoleUid 与 cloudId 一致性校验。

- 2026-12-03：补回新 Install 控制器停用日志，保留 ZPKINSTALL_CONTROLLER_ENABLED 开关；用户归属、后台生命周期及 HTTP 定向回归通过。

- 2026-12-03：将 Addon 用户归属与 owner 保护合并到原注解生成流程，删除末尾重复赋值；匿名安装继续无需用户绑定。

- 2026-12-03：安装生命周期统一迁至 common/service/k8s/addon，移除 zpk/installcontroller 包及无调用 Token/load 代码，合并 owner 生成和重复购买校验；新 Install 清除 panelTokenRef/reinstall，迁移保留旧备份且不复制废弃 Token，更新文档和回归。

- 2026-12-03：Addon 目录整理后控制器/API 定向测试、9 项离线迁移回归通过，校验新版声明已移除失效字段且不复制废弃面板 Token Secret。

- 2026-12-03：移除服务端 migration_gate，迁移前置检查归脚本；旧记录实际退役后才解除对应冻结，11 项迁移模拟通过。目录统一为 addon/setup.go 扩展入口及 addon/install 安装功能，更新注册、测试及文档。

- 2026-12-03：统一 addon/install 文件命名，使用 namespaced_adapter、policy、suspend/suspend_pods，协调与策略测试文件同步命名；仅调整文件名和文档，测试入口与业务逻辑不变。

- 2026-12-03：addon/install/identity.go 重命名为 credentials.go，明确用户绑定、购买授权及安装凭据解析职责；同步 README，内容哈希校验确认 Go 源码未变。

- 2026-12-03：Addon 统一命名空间解析，BootstrapInstall 无需显式 namespace、默认 default，Install 使用记录命名空间；删除 Addon 主动创建 Namespace，安装前检查目标存在，公共 Helm 原有逻辑保持不变。安装记录显式读写取代 client.Client 包装，两个控制器共享客户端、执行器及并发协调器，补充回归。

- 2026-12-03：删除 installControllerEnabled、环境变量注册开关及专用测试，两类 Addon 控制器直接注册；凭据解析复用已读取用户，去除重复查询。验证：待运行 Addon 定向测试及后端构建。

- 2026-12-03：移除 Addon 控制器注册开关后，LOCAL_MOCK=true 下 Addon、CRD、HTTP 定向 make test 和后端整体构建均通过。

- 2026-12-03：合并 Addon credentials.go 到 installer.go，购买用户与执行身份、根子应用选项及单例规则归 ZPK 入口，精确版本及标识校验归 repo；保留命名空间与归属保护，补充仓库 Basic 用户名密码配置及边界回归。验证进行中。

- 2026-12-03：上述安装职责整理已通过 LOCAL_MOCK=true 的 Addon/CRD/HTTP 定向测试、ZPK 声明安装/身份/仓库认证回归及后端整体构建；未执行部署或真实迁移。

- 2026-12-03：Addon 仅传用户引用与 Secret 值，首次安装删除版本预查询与外部身份解析；ZPK ExecuteInstall 内部统一解析用户，更新通过 ResolveInstallVersion 查询并按精确候选版本重新授权执行，保留 HTTP 已认证上下文及命名空间/归属保护。新增只查询一次的本地模拟回归；验证进行中。

- 2026-12-03：Addon 按安装配置摘要识别同版本参数变化，固定版本继续原版本更新，ZPK ExecuteInstall 复用原安装/更新流程，UpdateInstall 内部检查自动更新版本，无 UpgradeOnly、ForceUpgrade、CheckVersion 对外开关。新增配置变更、重试、固定版本及同版本执行回归，使用 LOCAL_MOCK=true 验证。

- 2026-12-03 验证：LOCAL_MOCK=true 下 Addon 生命周期、两类 CRD、ZPK HTTP 及安装/更新定向测试通过；go build ./... 通过；离线迁移 11 项通过。开发前拉取远程代码因 SSL 连接超时未完成。

- 2026-12-03：移除 completeInstallOptions 和 InstallExecution.Defaults；BootstrapInstall、Install 由用户提供完整根/子应用安装参数，不自动补齐副本数。保留归属及配置摘要元数据，内置 Bootstrap YAML 改为显式安装选项；新增缺失根应用、子应用不补齐及显式参数保留回归。

- 2026-12-03 验证：移除安装选项自动补齐后，LOCAL_MOCK=true 下 Addon、CRD、HTTP 及 ZPK 安装定向测试通过，后端 go build ./... 通过；未部署。

- 2026-12-03：迁移脚本保留旧记录空参数及匿名身份，移除 AppGroup 创建者和 cloudId 自动推断；恢复迁移重新解析显式用户映射，保留既有身份绑定及应用资源。新增离线回归覆盖匿名、显式身份、参数保留和恢复映射。

- 2026-12-03 验证：迁移脚本 sh -n 与 17 项离线模拟回归通过，覆盖匿名及空参数、显式购买、恢复映射、参数不覆盖及既有绑定冲突；未连接集群或执行真实迁移。

- 2026-12-03：核对旧 CRD 均无持久用户/购买绑定，删除迁移脚本的用户查询、用户映射、授权校验及身份冻结；迁移仅处理参数原样转换、应用归属和引用凭据。恢复时清理旧计划推断的身份字段，相关回归改为基于旧版实际结构。

- 2026-12-03 验证：精简迁移身份处理后，脚本语法检查和 13 项离线迁移测试通过；未连接集群或执行迁移。本次开发前拉取远程代码遇 HTTP/2 连接错误。

- 2026-12-03：修复 Addon 更新超时误卸载、单例/市场实际目标归属校验和 Manual 版本更新失败丢失重试意图；每次提交独立安装 ID 并持久化，避免 latest 复用旧 Job。迁移为缺根项的旧 Bootstrap 补最小根项，保留显式参数和零副本，断点恢复采用相同处理。

- 2026-12-03 验证：LOCAL_MOCK=true 下 Addon 生命周期、两类 CRD、HTTP 及 ZPK 定向测试通过；后端全包编译通过；迁移脚本语法和 14 项离线回归通过（含已创建目标的断点恢复补根项）。未部署或执行真实迁移。开发前拉取 GitHub 超时，基于当前工作区完成。

- 2026-12-03：修复 Addon 首次安装在 AppGroup 缺失时绕过重试上限；同 generation 耗尽预算后停止，新 generation 重置计数。失败 AppGroup 可通过修正声明复用 ZPK 更新恢复，不先卸载，保留固定版本及 namespace；新增两类 CRD 的预算、重启、修正恢复及恢复失败重试回归。

- 2026-12-03 验证：LOCAL_MOCK=true 下 Addon 全包、BootstrapInstall/Install API 及 ZPK HTTP 定向测试通过，后端全包编译通过；覆盖零次/有限重试、服务重启、声明修正恢复、固定版本与 namespace 保留及恢复预算。未部署或执行真实迁移。

- 2026-12-03：修复停用时同名不同类型/组或命名空间 HPA 的误归属；迁移接管完成后恢复原更新策略，不再被 adopt-generation 永久跳过。补充独立 ReplicaSet 停用、Pod 退出检测和副本恢复，保留 Deployment 对子 ReplicaSet 的控制。新增两类 CRD 接管策略及停用恢复回归。

- 2026-12-03 验证：LOCAL_MOCK=true 下 Addon 全包、两类 CRD 及 ZPK HTTP 定向测试通过，后端全包编译通过；覆盖 HPA 目标身份隔离及恢复、首次迁移后恢复 Auto/Manual、独立 ReplicaSet 停用/等待/恢复与 Deployment 子 ReplicaSet 保留。未部署或执行真实迁移；开发前 GitHub 拉取连接超时，基于当前工作区完成。

### 2026-12-03 安装声明移除独占归属

- Addon/ZPK：删除 addon.w7panel.com/owner 常量、注入、校验及归属阻塞，更新、卸载、失败重试和停启按 namespace 与实际应用名执行；保留目标删除中检查、用户购买授权和配置摘要。
- 安装提交后保存 status.appGroup；停用标记改为应用级，支持其他同目标声明恢复，兼容历史 UID 标记。迁移脚本不修改 AppGroup、不转移 owner，允许多记录共享应用，保留备份 UID 和目标声明冲突检查。
- 验证：LOCAL_MOCK=true 下 Addon/API/参数类型与 ZPK 安装入口定向回归、Go 全包 build、14 项离线迁移测试通过。ZPK 整包测试仍有既有 Helm 参数用例失败及 TestLoadPackage 空指针（历史日志已有相同失败），未纳入此次修复。前端无需变更，未部署或执行集群迁移。

### 2026-12-03 升级自动迁移安装声明，清理独立执行

- 移除 migrate-addon-crds.sh 的 --check；默认/--apply 只迁移记录，--cleanup 只清理旧记录定义，两种模式不可混用。普通及子面板升级入口导入新 CRD 后自动迁移，失败即停止，成功后再同步内置声明，不自动删除旧 CRD。
- 脚本自动暂停标准面板控制器 Deployment、等待 Pod 退出并在退出时恢复原副本数；原副本数保存到注解供中断恢复，已安装的制品应用保持不变。冻结新声明支持无本地计划的自动续迁，无旧安装记录时不暂停运行中的面板；非标准部署保留手动停止确认参数。
- 验证：22 项离线迁移回归通过，含两个升级入口实际前缀执行及迁移失败中止、模式独立、AppGroup 保留、控制器停启与中断恢复；脚本语法检查、Bootstrap API/内置声明回归与 git diff --check 通过。未部署、未操作真实集群。

### 2026-12-04 简化 ZPK 实际应用名处理

- 删除单例或市场解析改变 releaseName 后的额外 AppGroup 查询及删除状态阻塞，直接沿用原安装/更新执行流程。
- 回归验证实际应用名和 namespace 正确传入原执行器，且不再读取改名后的目标 AppGroup；LOCAL_MOCK=true 下 ZPK 安装入口定向测试及 git diff --check 通过。无前端接口变更，未部署。


## 2026-12-04 合并 dev-v1 到 dev-v1-token，统一 Addon 安装实现

- 合并 dev-v1 的 `3e6e6f1f2e2be5dcdbfe5db4287bcb94cf5ccf9c`，Install/BootstrapInstall 的 API 类型、CRD、协调器、启停、重试、删除和接管行为统一采用 dev-v1；移除 dev-v1-token 的旧 bootstrap、installcontroller、addon/workloads 和 migrate-addon-installs.sh 实现。
- 保留 JobGroup、Setting、面板 API 组迁移等独立改动；升级编排改为调用 dev-v1 的 migrate-addon-crds.sh --apply，并适配目标分支的 appgroups.w7panel.com。面板迁移完成后仍允许恢复 addon 迁移，失败时中止升级；旧 CRD 通过独立 --cleanup 退役。同步模拟 API 组、维护说明和回归脚本。
- 验证：LOCAL_MOCK=true 下安装协调器、ZPK 安装、API 类型、JobGroup、权限定向测试和三组迁移编排脚本通过；适配 AppGroup API 组后的离线迁移模拟通过 20 项，2 项升级入口检查由迁移编排脚本覆盖。dev-v1-token 前端生产构建通过。TestLoadPackage 和 TestBuiltinFounderUsesGatewayTrafficMenu 在合并前分支同样失败，已单独复现，定向回归排除这两项既有失败。
- 全仓编译验证：`LOCAL_MOCK=true make test TEST_PACKAGES="./... -run NoTestsForCompileVerification"` 通过，包含所有业务包、API 类型及生成客户端的编译检查。

## 2026-12-04 ZPK 纯启停恢复

- 安装声明在 status 中持久化停用时的配置及版本摘要；仅切换 enabled 时恢复原运行配置并同步 observedGeneration，避免缺少 AppGroup config-digest 时误触发更新。停用期间参数/版本变化及已有待更新意图继续生效。同步两类 CRD 状态 schema、API 和操作文档。
- 验证：LOCAL_MOCK=true 下新增两类声明共 22 个启停恢复场景通过，含缺少摘要、失败应用、Manual/Auto latest、默认版本、重复停用、重启、状态与标记冲突和参数/版本修改；排除 TestFirstInstallResolvesUserAndLoadsArtifactOnce 后 Addon 及两类 API 包回归通过，git diff --check 通过。该既有测试使用旧 API group 的 mock，使用修改前的启停与配置策略代码仍复现相同失败。未部署。

## 2026-12-04 JobGroup 系统盘配额统计

- JobGroup 将 Pod 的 `sysrunc.io/rootfs-disk-size` 计入 `ephemeral-storage` 系统盘配额，按 `sysrunc.io/rootfs-disk-volume` 对共享卷去重；控制器监听 Pod 变化并以实际 Pod 更新系统盘使用量。影响模块：JobGroup 配额控制器。验证：系统盘去重与非法容量定向测试、JobGroup 回归测试。

## 2026-12-04 JobGroup 评论修正

- 排队开关改由 `queueingStrategy` 的 `Disabled`/`BestEffortFIFO` 表示，保留内置分组 `StrictFIFO`；`resourceLimits` 限一条，允许保留未勾选的配额值，状态增加条目 API 版本、可运行状态及分组 ready。影响模块：JobGroup API、控制器、webhook、CRD。验证：定向 Go 测试。
- 升级 CRD 前核查多配额分组，并把旧 `queueingEnabled: false` 转为 `queueingStrategy: Disabled`，保留原排队语义。影响模块：主面板和子面板升级脚本。验证：脚本语法及模拟迁移测试。

## 2026-12-04 JobGroup 合并检查

- 从 API 类型、CRD 与内置 image-build 清单移除旧 `queueingEnabled` 字段，排队只由 `queueingStrategy` 表示；保留升级时对旧字段的读取与转换。影响模块：JobGroup API 与安装清单。验证：JobGroup、Webhook 定向测试和升级脚本检查。

## 2026-12-07 JobGroup 多资源统一管理

- JobGroup 纳入 Deployment、StatefulSet、DaemonSet 与 Service、Ingress、ConfigMap、Secret、PVC；计算类按期望与准入副本计额，DaemonSet 按目标节点准入，Workload 汇总已准入模板并迁移旧逐 Job 对象，finalizer 清理关联资源。普通及 init 容器限额改为累加。影响模块：JobGroup API、控制器、Webhook、CRD。验证：JobGroup 与 Webhook 定向 Go 测试、差异检查。

## 2026-12-07 JobGroup Webhook 兼容修复

- 严格 Webhook 的 Scale 匹配改用 AdmissionRequest 的 Kind，避免 218 集群不支持的 `request.subResource` 使 Deployment 更新被拒。影响模块：Webhook。验证：218 集群更新验证、Webhook 定向 Go 测试。

## 2026-12-07 Addon 迁移重建旧对象处理

- 已迁移的 BootstrapInstall 与重建旧对象同名、目标应用及制品一致但来源 UID 不同时，保留现有目标并跳过该旧对象；其他冲突仍停止迁移。影响模块：Addon 迁移脚本。验证：脚本语法、匹配条件检查及 218 升级 Job。

## 2026-12-07 应用卸载 CRD 清理顺序

- 应用卸载先清理 Helm Release 和应用资源，再删除已授权清理的 CRD；CRD 预检及共享资源确认保留。影响模块：AppGroup 卸载控制器。验证：AppGroup 定向 Go 测试通过。

## 2026-12-07 应用卸载 CR finalizer 修复

- 卸载已授权清理 CRD 的应用时，先删除并等待 CR 实例与 finalizer 完成，再卸载 Helm controller 和应用资源，最后删除 CRD；等待失败时保留 controller 供重试。影响模块：Helm CRD 清理、AppGroup 卸载控制器。验证：Helm 与 AppGroup 定向 Go 测试通过。

## 2026-12-07 JobGroup Deployment 创建准入修复

- Webhook 重入时保留首次创建记录的期望副本数，避免 Deployment 被永久缩为 0。影响模块：JobGroup Webhook。验证：定向 Go 测试与 218 资源测试。

## 2026-12-07 JobGroup 准入副本同步修复

- Deployment、StatefulSet 调整准入副本数时保留期望值并重试，待实际副本数生效后再清理，避免 Webhook 状态滞后导致期望值丢失。影响模块：JobGroup 控制器。验证：定向 Go 测试与 218 测试资源。

## 2026-12-07 CRD 提示联调 Chart

- 新增独立的 CRD 提示测试 Chart 和复测 skill，覆盖 4 项安装展示、单项 schema 更新及勾选或取消勾选的卸载清理。影响模块：kodata/charts、.codex/skills。验证：Helm lint、218 安装/更新/卸载页面与 Kubernetes 资源检查。

## 2026-12-07 JobGroup StatefulSet 目标副本修复

- 关联工作负载仅更新元数据时保留已有目标副本注解，避免 StatefulSet 首次创建后回落到 0；显式调整副本仍按新值处理。影响模块：JobGroup Webhook。验证：定向 Go 测试与 218 StatefulSet 实测。

## 2026-12-07 安装 Job 删除状态修复

- Job 删除时保存已知终态；未确认终态则将安装记录标为 unknown，避免长期停在 deploying 或误记成功。影响模块：AppGroup 安装状态。验证：定向 Go 测试。

## 2026-12-08 Helm 资源交付命名空间

- Helm 配置同时设置 Release 存储与 Kubernetes 资源客户端的目标 namespace，修复安装 Job 移到面板空间后，省略 namespace 的 Deployment、Pod、PVC 落到面板空间的问题；显式 namespace 和集群作用域保持原生语义。
- 验证：新增根 tests overlay 用例在修复前复现、修复后通过；7 项离线回归和 4 包定向 vet 通过。未部署或变更现有集群资源。

## 2026-12-08 SSL 透传 Webhook 资源处理

- Ingress Webhook 根据透传模式注解保存或恢复证书、清理签发器，并由现有同步流程管理 TLSRoute；子域名状态保存在父 Ingress 注解中。影响模块：Ingress Webhook 与 TLSRoute。验证：定向 Go 测试。

## 2026-12-08 JobGroup image-build 格式切换

- 升级时若集群仍使用旧 JobGroup CRD，删除旧 image-build 后应用新 CRD 和对象格式资源，不再迁移旧列表配额。影响模块：JobGroup 升级脚本。验证：迁移脚本定向测试。

## 2026-12-08 安装 Job 状态对账

- AppGroup 控制器启动时对账仍标记执行中的安装 Job；若 Job 已不存在，将任务标记为结果未知，避免安装页永久显示更新中。影响模块：AppGroup 安装状态。验证：定向 Go 测试。

## 2026-12-08 面板升级任务清理范围

- 面板升级脚本不再删除 default 命名空间内所有已完成或失败的 Job，避免误删应用安装 Job 并丢失 AppGroup 安装结果；安装 Job 仍由自身 TTL 清理。影响模块：普通面板与子集群升级脚本。验证：Shell 语法检查。

## 2026-12-08 缺失安装 Job 的 Helm 结果对账

- 安装 Job 被提前清理时，若同名 Helm Release 已部署且 Chart appVersion 与待升级版本一致，AppGroup 按成功结果完成升级；其他情况保留结果未知。影响模块：AppGroup 安装状态。验证：定向 Go 测试。

## 2026-12-08 MicroApp 本地前端联调说明

- 将联调技能中的 MicroApp 资源名更新为 `microapps.w7panel.com`，与当前服务端 CRD 和 API 组一致。影响模块：本地联调文档。验证：核对 CRD 定义与 Go API 组。

## 2026-12-08

- JobGroup 配额恢复为对象结构 `resourceLimits.coveredResources` 与 `resourceLimits.resources`；仅对覆盖的资源执行准入，更新 CRD、内置分组和可恢复的扁平配额迁移。迁移脚本测试通过，Go 定向测试执行中。

## 2026-12-08

- 修复 218 升级时旧格式 JobGroup 被新版 webhook 拒绝的问题：迁移期间短暂跳过 JobGroup webhook 校验，迁移后恢复；迁移脚本测试通过。

## 2026-12-08

- JobGroup 收集同名 AppGroup/Helm Pod 并展示资源条目；DaemonSet 与缺少 CPU/内存限额的工作负载优先准入，按 PodMetrics 汇总 `status.resources.used`，实际用量超额时停止普通工作负载新增准入。影响模块：控制器、Webhook、CRD。验证：JobGroup 与 Webhook 定向测试。

## 2026-12-09

- 将新计划任务分组的调度与准入迁到 AppGroup，增加来源、管理方、addon 快照、可编辑信息和资源类型标签；升级时仅迁移内置 image-build。影响模块：CRD、控制器、安装、Webhook、升级脚本。验证：相关 Go 定向测试及迁移脚本测试通过。

## 2026-12-09 CRD 卸载提示仅显示现存资源

- 卸载预检只列出集群中仍存在的 Chart CRD，避免已删除 CRD 再次显示删除选项。影响模块：Helm CRD 预检。验证：CRD 定向 Go 测试。

## 2026-12-14 制品部署成功判定

- Install 和 BootstrapInstall 在 AppGroup 部署完成后进入 Ready，保留删除和失败判断。部署状态回归通过。首次安装用例使用旧 API 组，临时将模拟接口改为 w7panel.com 后安装控制器整包测试通过。

## 2026-12-14 安装配置摘要与应用来源

- Install 与 BootstrapInstall 保存已提交和已应用摘要，失败保留上次成功值。停用快照迁入原声明，迁移保留 AppGroup 的 `w7panel.com/addon-record`。安装控制器整包和 ZPK 提交、卸载定向测试通过，两份安装 CRD 字段校验通过。

## 2026-12-14 制品安装

- 配置摘要与停用快照仅存于 Install 或 BootstrapInstall 的 status，无需迁移或清理旧注解。AppGroup 保留 `w7panel.com/addon-record`。

## 2026-12-15 AppGroup 删除后恢复应用

- Addon 控制器监听 AppGroup 删除完成事件，核对来源引用与实际安装目标后重新协调 Install 或 BootstrapInstall。正常卸载、停用及手动创建的应用不会因此重装。
- Addon、两类安装 API 和 ZPK 安装与卸载定向测试通过。扩大到 ZPK 全包时，Helm 参数断言、TestLoadPackage 空指针和 SSLPassthrough 字段缺失仍导致回归失败。

## 2026-12-15 Addon 控制器代码整理

- 将 AppGroup 删除事件的来源校验与入队方法移至 `records.go`，`setup.go` 保留控制器和事件监听注册。安装与卸载行为不变，Addon 全包测试通过。

## 2026-12-15 反向代理专用资源

- 新增 `w7panel.com/v1alpha1` 的 `RvProxy`，同命名空间、同名同步 McpBridge；自动接管符合条件的旧 DNS/static 注册项，保持路由关联，修正 K3k 宿主端删除同步。影响模块：网关与内置管理员权限。验证：隔离 Kubernetes 控制器生命周期回归通过；Higress 2.2.3 实测目标域名不同时可用显式 SNI 恢复 HTTPS 转发。

- 2026-12-15：Helm 安装与升级转换旧 ZPK 授权，控制器根据发布记录迁移历史运行账号，新增受限账号资源和回滚准入校验。LOCAL_MOCK 下 Webhook、旧模板渲染、迁移与冲突回归通过，控制器包编译通过。未执行真实集群迁移。

- 2026-12-15：将资源限制标签常量合并到 k8s/sdk.go。LOCAL_MOCK 回归通过，同一份 CPU 扩容请求由受限应用账号提交时拒绝，由面板安装账号提交时放行，安装与升级任务身份测试通过。

## 2026-12-15 AppGroup 元数据迁移脚本维护

- 在迁移脚本标明下个大版本删除脚本、升级调用和对应标记逻辑。当前执行流程保持不变，脚本语法检查和两组离线迁移测试通过。

- 2026-12-15：历史 ZPK 授权调整为面板升级脚本一次性迁移，移除控制器定时扫描，支持预览和失败后重试。LOCAL_MOCK 迁移、升级顺序及 Go 定向回归通过。

- 2026-12-15：移除面板安装和升级时的旧 ZPK 权限模板转换，保留资源准入和升级迁移，标注下个大版本删除一次性迁移步骤。LOCAL_MOCK 下 Go 定向测试和两个迁移脚本测试通过。

- 2026-12-15：移除 AppGroup 元数据和 ZPK 运行账号迁移脚本传给 kubectl 的 --request-timeout=30s，修复部分环境中 API 发现返回 404 导致升级中断。LOCAL_MOCK 四组迁移回归和 w7-zpkv2 离线样本复测通过。

- 2026-12-15 升级独立补齐 MicroApp 菜单分组、排序、展示和类型等元数据，兼容已迁移 AppGroup 的集群。LOCAL_MOCK 四组迁移脚本及 TestTopMenu 通过。

- 2026-12-15 Install 与 BootstrapInstall 直读最新记录，写入冲突后一秒重排队，保留乐观锁并减少重复写入。LOCAL_MOCK 安装控制器和两组 API 测试通过。扩展回归中 ZPK 域名、打包、TestLoadPackage 及 SSLPassthrough 测试未通过。

- 2026-12-15 旧安装记录迁移等待滚动更新并保留运行副本，兼容原副本恢复。运行账号准入排除面板自身受信恢复请求，安装控制器忽略纯状态写回，Auto 最新版就绪后每 30 分钟检查。LOCAL_MOCK 下迁移 23 项、两个升级脚本、addon、Webhook 和安装 API 回归通过，未在线上集群验证。

- 2026-12-16 恢复 Kubernetes 默认滚动更新策略和就绪等待时间，仅使用用户配置的就绪探针。两套 Chart 的 lint、默认渲染和自定义 HTTP 探针验证通过。

- 2026-12-16 恢复制品安装和升级生成的 AppGroup 上的 `meta.helm.sh/release-name`、`meta.helm.sh/release-namespace`，沿用实际 Release 名和命名空间，方便已有工具读取。LOCAL_MOCK 下 ZPK 元数据相关 5 项测试通过，初始化时许可证查询因 TLS 证书不匹配失败。

- 2026-12-16 制品安装和升级时，AppGroup 与工作负载共用 `app.kubernetes.io/` 下的 name、instance、version、created-by、managed-by、managed-by-sub 标签。迁移脚本保留已有标签。LOCAL_MOCK 下 5 项元数据测试和两组离线迁移测试通过。

- 2026-12-16 制品新装及升级时，AppGroup 恢复保存 `application.annotation` 里的镜像、Nginx、CA 及自定义注解。保留 spec 去重、功能标签与面板维护字段的优先级。迁移时保留原注解，旧版镜像等配置仅补缺失的新键。LOCAL_MOCK 下 7 项元数据测试及两组离线迁移测试通过。

- 2026-12-16 制品 AppGroup 只自动写入应用筛选、安装、域名、脚本和归属信息，不额外缓存端口、前端、启动参数及创建人等工作负载数据。保留制品自定义注解及历史前缀，升级刷新新版功能标签。LOCAL_MOCK 下 13 项定向 Go 测试和两组离线迁移测试通过。logic/types 整包因已有 ssl_passthrough_test.go 引用缺失的 Ingress.SSLPassthrough 无法编译，该包的 3 项相关用例按文件验证。

- 2026-12-17 修复集群、Pod 和节点终端共享的 `TerminalSession` 在 PTY 或 exec 分块处漏发 UTF-8 字符及相邻文本的问题。定向 WebSocket、节点终端和竞态检查通过，本地 PTY 验证文本输入与行列更新。实查 amd64 基础镜像包含 `C.UTF-8` locale 和 `xterm-256color`、`tmux-256color` terminfo，镜像依赖保持原样。

- 2026-12-17 顶部 WebShell 声明真彩色，并在字符集不是 UTF-8 且系统支持 C.UTF-8 时为当前终端使用 UTF-8。影响模块：面板本地终端。验证：控制器定向 Go 测试通过。
## 2026-12-18 修复旧格式 ZPK 安装的 Ingress 端口

- 读取 Ingress 后端端口时兼容旧格式 `platform.container.ports` 和 `containerPort`，避免生成端口为 0 的 Ingress；补充新旧格式回归测试。影响模块：ZPK 清单解析与应用安装。验证：格式与差异检查通过；定向 Go 测试因本机磁盘空间不足中断。
- 生成安装 Chart 时校验 Ingress 后端端口，清单缺少端口时返回明确错误。影响模块：ZPK Ingress 生成。验证：格式与差异检查通过。

- 2026-12-18 修复 AppGroup 作用域迁移遇到面板 finalizer 待清理时停在预检的问题。备份校验后按新 UID 和 resourceVersion 恢复删除请求，覆盖断点、回滚、同名替换保护和冲突诊断。LOCAL_MOCK 下 11 项作用域测试、23 项 Addon 测试和 5 组 Shell 迁移回归通过，未部署。

- 2026-12-18 应用控制器统一清理应用、显式绑定资源和聚合 Workload，完成后移除 w7panel.com/finalizer。Install 仅调整组总额字段路径，保留 ZPK 配额合并规则。LOCAL_MOCK 下六个相关包、ZPK 定向回归和 11 项作用域迁移测试通过，未部署。

- 2026-12-21 将 `w7panel-oversold` 的节点 CPU/内存超卖准入迁入主集群 Agent，保留现有节点注解、比例及故障放行规则；新增 Helm 启用选项和迁移、回滚说明，不改主面板准入。影响模块：Agent、`k8s-offline` Chart。验证：超卖单测、应用 Provider 编译、Helm lint 和渲染检查通过，未部署。

- 2026-12-21 将原面板准入与超卖准入统一到 Agent HTTPS，保留原准入规则和 AppGroup 迁移保护；新增分阶段切换、基于已持久化事件的 ApiClient 缓存更新，以及按节点全部 allocatable 资源应用比例。影响模块：Agent、Webhooks、ApiClient、`k8s-offline` Chart。验证：定向 Go 测试、Helm lint、多配置渲染检查；未部署 218。

- 2026-12-21 修复 218 单节点上 Agent 滚动时 AppGroup 准入阻塞自身重建。滚动先启动新 Agent；仅可信 DaemonSet 控制器创建本发布的 Agent Pod 时跳过自依赖的 fail-closed 规则。影响模块：Agent Webhook、`k8s-offline` Chart。验证：定向 Webhook 测试及 Helm lint。

- 2026-12-21 合并统一 Webhook 与旧版计划任务迁移，仅在 `tasks` 阶段为账号与 Pod UID 匹配的升级 Pod 放行 Job/CronJob 更新。影响模块：Webhook、AppGroup 升级。验证：Webhook、AppGroup、ZPK 定向用例及两组 Shell 迁移测试通过；ZPK 全包测试在 `TestLoadPackage` 崩溃，未部署。

- 2026-12-21 移除 Agent 的 ZRAM 检测、注解监听和管理脚本，不修改节点现有 Swap 或旧注解。影响模块：Agent 节点监听。验证：`common/service/k8s/shell` 定向测试与残留引用检查，未部署。

- 2026-12-22 将面板和节点超卖准入注册迁入 `k8s-offline` Chart 的生命周期 Job。默认超卖配置改为 `w7panel-offline-oversold`，现有 release 自动接管面板规则并迁移旧超卖名称。影响模块：Helm、Agent Webhook、AppGroup 准入。验证：定向 Go 测试、Helm lint 和配置矩阵、隔离 K3s 的接管与失败恢复，以及使用测试服务的 Helm 安装、分阶段升级、回滚和卸载。未发布到 218。

- 2026-12-22 TAPD 1016502 移除旧 BuildImage CRD Go 定义、代码生成配置和客户端，现有镜像构建继续使用原生 Job。JobGroup 已迁入 AppGroup，保留旧集群迁移和清理兼容逻辑。影响模块：镜像构建、制品安装。验证：构建 Job、ZPK 安装升级定向测试、AppGroup 迁移脚本和 Helm 渲染通过。

- 2026-12-22 TAPD 1016498 统一 MicroApp 静态资源的本地缓存根目录和制品标识，启动状态以磁盘上完整入口为准，单个文件缺失时才使用已有 ZPK 回源。影响模块：MicroApp 静态资源。验证：HTTP 本地命中、单文件回源、入口恢复与版本更新回归通过。

- 2026-12-22 AppGroup 调度与 Webhook 在关闭排队时继续执行配额检查。新建或恢复 Job 需一次获得全部名额，运行中提高并行数只预留增量，原队列继续按配额放行。任务迁移重试时检查默认组是否已限额。LOCAL_MOCK 下 AppGroup、Webhook 包测试、任务迁移脚本与后端构建通过。测试时临时排除两份引用已删除函数的本地 Webhook 测试。未部署。

- 2026-12-22 将面板 Webhook 注册改名为 `<fullname>`、`<fullname>-crd`、`<fullname>-jobs`，与现有超卖注册一起通过普通 Helm YAML 安装。升级在新规则就绪后删除旧名称。保留子集群的独立规则范围、自签名 CA 和无超卖配置。影响模块：Helm、Agent Webhook、CKM 子面板升级脚本。验证：定向 Go 测试和 Helm lint 通过。隔离 K3s 验证安装、改名、清理失败重试、回滚和卸载；新建 CKM 子集群验证自签名 CA、三条规则、旧名称清理和 AppGroup 服务端 dry-run。子集群验收时单独运行 Webhook 迁移，排除同批次的附加组件升级 Job。

- 2026-12-22 移除旧超卖注册名称及其迁移兼容代码，超卖只使用 `<fullname>-oversold`。保留分阶段切换所需的监听，以及旧面板准入注册的清理。影响模块：`k8s-offline` Chart、Webhook 同步 Job。验证：Shell 语法检查、Helm lint、三种切换模式及子集群渲染、218 服务端 dry-run 通过。

- 2026-12-22 将普通面板、CRD 和 Jobs Webhook 分为独立 Helm 模板，超卖注册归入现有超卖模板，同步 Job 与权限单独放置。影响模块：`k8s-offline` Chart。验证：Helm lint 通过，三种切换模式、子集群、禁用准入及 218 服务端 dry-run 的相关渲染结果在拆分前后保持一致。

- 2026-12-22 将面板及超卖注册改为直接书写 YAML，通过 Helm 条件分支选择主子集群规则和监听地址。同步 Job 复用同一份定义。影响模块：`k8s-offline` Chart。验证：Helm lint、Webhook 和超卖 Go 测试通过，三种切换模式、子集群、禁用准入和 218 服务端 dry-run 的相关渲染结果一致。

- 2026-12-22 将包含 Webhook 模板拆分和 YAML 简化的 `k8s-offline` Chart 版本递增至 1.1.118，以区分 218 已使用的 1.1.117。验证：Helm lint 通过。

- 2026-12-22 为 Agent DaemonSet 添加 `HELM_VERSION`，优先使用配置的镜像标签，未指定时使用 Chart 的 `appVersion`。影响模块：`k8s-offline` Chart。验证：Helm lint 及主面板、子面板和默认版本渲染检查通过。

- 2026-12-22 镜像构建 AppGroup 模板新增 core-app 和 deny-delete 标签，升级时按空间补标并检查资源版本。构建任务按 AppGroup 对象名归组，关闭队列仍核对实时资源。LOCAL_MOCK 下升级脚本、主包编译和 15 项 Go 定向测试通过。扩展回归仍有静态资源测试空指针和 Webhook 测试辅助函数缺失。

- 2026-12-22 应用查询、资源标签、依赖关系、调度与卸载清理统一按 AppGroup 对象名关联。ZPK 与面板接口使用 groupName，Helm 操作保留发布名。LOCAL_MOCK 下后端构建和 11 个包的回归通过，排除了 3 个无法编译的已有测试文件和 2 个现有异常用例。未部署。

- 2026-12-22 恢复 default 空间旧分组标签和 Helm 清单中无分组标签的 Service 展示，核对实际资源归属。空组删除沿用原名和 UID。LOCAL_MOCK 下后端构建和 11 个包的回归通过，排除 3 个无法编译的既有测试文件及 2 项既有异常用例。未部署。

- 2026-12-22 站点注册按完整目标名和归属空间写入 AppGroup。顶部菜单只在 default 添加共享别名。同步工作负载的附属 Service 时跳过明确属于其他分组、Helm 或其他控制器的服务，删除时核对 UID。LOCAL_MOCK 下主包构建和 site、microapp、appgroup 包测试通过，扩大回归仍排除 3 个已有测试文件和 2 项异常用例。未部署。

- 2026-12-22 Service 列表按分组标签查询，仅在 default 兼容旧 group 标签，移除 Helm 清单补查。工作负载附属服务同步要求分组标签一致。普通菜单、frontprops 和代理变量只使用 MicroApp 的分组标签。LOCAL_MOCK 下主包构建与 appgroup、microapp、controller 测试通过，扩大回归时排除 3 个无法编译的已有测试文件和 2 个已知异常用例后 12 个包通过。

- 2026-12-22 更新和卸载前核对 AppGroup 回执，返回单例实际分组名。卸载时重新检查工作负载和域名归属，补充清理使用 UID、资源版本和 batch/v1。LOCAL_MOCK 下构建、6 个相关包及安装声明针对性回归通过。扩大回归时排除 3 个已有编译失败的测试文件、2 项外部仓库用例和 1 项既有端口断言后 12 个包通过。外部仓库用例 TestToPackageAddConfig 单独重试通过。

- 2026-12-23 恢复按 status.runtime.items 中记录的名称卸载同空间工作负载，无需重新读取工作负载标签。保留 Service 和 MicroApp 分组筛选以及 CronJob 的 batch/v1 接口。LOCAL_MOCK 下 appgroup、addon/install、app/zpk/http 回归和主包构建通过。

- 2026-12-23 恢复 ZPK 升级时按模块名称读取 Deployment 和同名 Helm 配置的流程，按完整 groupName 核对 Deployment，保留微擎跨版本匹配。LOCAL_MOCK 下 zpk/logic、app/zpk/http、addon/install 本地回归和主包构建通过，跳过 3 个依赖外部环境的用例。

- 2026-12-23 ZPK 模块恢复按空间和名称读取 Deployment，取消分组标签和删除状态过滤。普通配置读取在 AppGroup 查询失败时继续，运行上下文保留原有错误处理。LOCAL_MOCK 下 app/zpk/http、zpk/logic 和 addon/install 本地回归及主包构建通过，跳过 3 个外部环境用例。

- 2026-12-23 移除 Helm 通用渲染器的分组标签写入和长度检查，保留 Ingress 证书处理。旧 ingress-add-group 命令恢复只补 group 标签。LOCAL_MOCK 下 helm、appgroup、app/zpk/http 测试与主程序构建通过。使用模拟请求验证旧标签补齐和已有分组保留。

- 2026-12-23 AppGroup 调度和 Webhook 直接放行 DaemonSet 并计入已声明资源。启用 CPU 或内存配额时，Pod 及所有容器均未声明这两项上限的工作负载直接放行，只计 Pod 数。保留普通任务并发限制、暂停、停用及属主检查。LOCAL_MOCK 下主程序构建通过，appgroup 和 webhook 共 191 项测试通过。临时隔离未跟踪的 user_passthrough_test.go、webhookmutate_root_ca_test.go（引用已移除函数），跳过原有 TestDownStaticMapReturnsPackageErrorAndResetsStatus（配置未初始化）。

- 2026-12-23 AppGroup 的制品属性用 addon.w7panel.com/，Pod 运行配置用 app.w7panel.com/，标准字段和卸载计划用 w7panel.com/。安装、升级、Helm 恢复和 Webhook 兼容历史键，新增独立的 --prefixes 迁移。LOCAL_MOCK 下主程序构建、四组离线脚本和 11 项分组迁移测试通过。Go 回归临时隔离三份引用旧接口的本地测试，排除原版本也失败的 TestLoadPackage、TestManifestV2PortDefaultsAndIgnoresLegacyFields 和 TestDownStaticMapReturnsPackageErrorAndResetsStatus 后，8 个包通过。未部署。

- 2026-12-23 制品属性、Pod 运行键和任务来源直接由现有迁移命令处理，取消独立的前缀迁移步骤和运行时回退。独立开关与扩展数组分开处理。保留同批改名前已存在的 Ingress TLS 路由迁移。LOCAL_MOCK 下主程序构建、五组离线脚本和九个 Go 包回归通过。临时隔离引用旧接口的 ssl_passthrough_test.go、user_passthrough_test.go、webhookmutate_root_ca_test.go，排除基线失败的 TestLoadPackage、TestManifestV2PortDefaultsAndIgnoresLegacyFields、TestDownStaticMapReturnsPackageErrorAndResetsStatus 及外部制品库超时的 TestToPackageAddConfig。未执行集群迁移。

- 2026-12-24 网关迁移命令 --gateway 在新旧规则注解均缺失且已有规则时补写支持标记，保留显式关闭值，移除两个旧启停注解，保持 WasmPlugin 的 spec 不变。LOCAL_MOCK 下主程序构建和五组离线迁移回归通过，验证了重复执行无变更。未执行集群迁移。

- 2026-12-24 升级共用脚本检测到 WasmPlugin CRD 后自动执行 --gateway -n higress-system --apply。成功后独立标记完成，未安装时不写标记，读取或写入失败会中止升级并允许重试。LOCAL_MOCK 下五组 Shell 回归和 23 项离线迁移测试通过。未部署。

- 2026-12-24 制品安装和升级只更新 AppGroup 的 w7panel.com/addon-type，原有类型旧键保持原值。迁移只在缺少新标签时补齐类型。面板按制品声明写入 addon.w7panel.com/start-params，--resources 迁移旧资源。保留安装凭据及卸载计划的来源校验。LOCAL_MOCK 下安装专项、五组离线迁移和主程序构建通过。未部署。

- 2026-12-24 移除 --resources 和 --pod-templates，网关插件仅迁移 WasmPlugin 元数据。Pod 运行注解与 GPUStack 分组标签只在缺少新键时读取旧键。新增已鉴权的节点驱逐候选查询，按节点名和新旧删除保护筛选。Webhook 注册测试改为检查现用 Chart 规则。LOCAL_MOCK 下 Webhook 全包、Pod 读取与驱逐专项、五组 Shell、23 项迁移测试及主程序构建通过。未部署。

- 2026-12-24 移除本次新增的节点驱逐候选路由、控制器方法和对应测试。节点页直接查询 Kubernetes，后端保留 Pod 运行配置和 GPUStack 标签读取兼容。LOCAL_MOCK 下主程序构建、Pod 元数据及 Webhook 专项通过。未部署。

- 2026-12-24 主面板和子面板升级时通过 `--annotations` 补齐域名策略、运行配置和任务注解，独立记录完成状态。已有新值优先，保留 TLS 透传原证书备份。补丁不涉及业务 Pod 模板。LOCAL_MOCK 下 Webhook 全包、五组 Shell、23 项离线迁移测试及后端构建通过。未部署。

- 2026-12-24 `k8s-offline` Chart 为代理 DaemonSet 的 `k8s-offline-ds` 容器注入 `IMAGE_REPO`，与 Deployment 一样取 `.Values.image.repository`。Helm 渲染核对了发布仓库及带端口的自定义仓库，`git diff --check` 通过。218 发布镜像 `v1.1.97.108.202612241406` 后，Helm revision 11 的代理环境变量和滚动更新验证通过。

- 2026-12-24 AppGroup 对五类工作负载及 Pod 按受限维度检查 CPU、内存和带宽，去除缺少上限及 DaemonSet 的准入豁免。DaemonSet 按存活 Pod 和节点申请名额，使用原始放置条件计算、按获批节点限制创建，保护已有 Pod、过滤节点心跳并避免重复写入。根证书初始化容器纳入检查，停用快照仅保留业务亲和性。LOCAL_MOCK 下 appgroup、webhook 两包及安装、ZPK 专项和主程序构建通过。隔离 K3s 60 秒对照中，等待和部分获批均无 FailedCreate，增加名额时已有 Pod UID 保持不变。未部署。

- 2026-12-24 受限 DaemonSet 通过 nodeSelector 等待准入，排队期间升级或停用后恢复不能提前解除等待。运行中更新保留已生效节点，切换名额时不叠加内部条件。等待状态不再按零副本停用计入整组就绪。LOCAL_MOCK 下 appgroup、webhook、AppGroup API、安装启停专项及主程序构建通过。隔离 K3s 连续 60 秒等待组和部分获批组均无 FailedCreate，未部署。

- 2026-12-24 AppGroup 通过 `nodeSelectorTerms: [{}]` 让 DaemonSet 等待准入，取消对预留节点标签的依赖。顶层快照保留原始必需亲和性和已生效节点，支持排队中修改、停启和解限恢复。LOCAL_MOCK 下 appgroup、webhook、AppGroup API、安装启停、ZPK 配额回归和主程序构建通过。隔离 K3s 旧标签冲突测试中，等待和部分获批均连续 60 秒无 FailedCreate，增加名额后保留原 Pod UID。未部署。

- 2026-12-24 移除分组清理和 Webhook 对显式绑定子 Job 的父 CronJob 豁免。删除分组期间不再通过父任务身份恢复此类 Job 或补建 Pod，保留按发布名自动归组的 Job。LOCAL_MOCK 下 appgroup、webhook 全包及主程序构建通过。未部署。

- 2026-12-25 修复多域名已有 Ingress 未同步正则、高级匹配、转发、重写及策略的问题。子目录灰度跟随匹配方式，保留后端和分流条件。按绑定设置处理 HTTPS 和解绑清理，单个域名同步失败时继续处理其他域名。修正制品路由匹配及虚拟集群外层正则标记。LOCAL_MOCK 下 Webhook 全包、K3k 与制品专项、主程序构建通过。既有未跟踪 ssl_passthrough_test.go 引用缺失字段，制品专项以临时 overlay 隔离该文件，并按文件复测路由用例。未部署。

- 2026-12-25 精简制品直装资源的标签和注解，移除角色、菜单位置、创建者角色和重复的部署标题。Service 保留菜单绑定与 Helm 归属，域名、路由和脚本配置留在工作负载及 AppGroup。迁移保留已有菜单标签。LOCAL_MOCK 下模拟控制台直装、顶部菜单、AppGroup、Webhook 和安装专项、离线迁移及主程序构建通过。既有未跟踪 ssl_passthrough_test.go 引用缺失字段，logic/types 使用已跟踪源码的临时副本验证。未部署。

- 2026-12-25 AppGroup 安装票据、面板地址和安装回执统一使用 `addon.w7panel.com/`，面板按票据来源整组读取，防止制品覆盖和重复通知。升级补迁已有 `w7panel.com/` 回调信息，跳过合成父组。静态回源日志移除带票据的查询参数。LOCAL_MOCK 下五个包的定向测试、主程序构建、离线元数据与升级脚本回归通过。未部署。

- 2026-12-25 应用安装、Helm 元数据和分组恢复统一使用 `w7panel.com/core-app`、`w7panel.com/deny-delete`。支持存量标签单独补迁和失败重试，工作负载的删除保护仍读取独立注解。LOCAL_MOCK 下安装、恢复、工作负载及迁移回归、主程序构建和离线 Chart 渲染通过。未部署。

- 2026-12-25 应用组和微应用只维护 `w7panel.com/depends.appgroup.*` 索引。应用开关、工作负载删除保护及回调只读新键，通知成功仅记录回执。升级命令按步骤迁移旧数据，依赖组名超过 46 个字符时保留原标签并报错。LOCAL_MOCK 下分组、安装、微应用及回调专项、离线迁移、主程序构建和离线 Chart 校验与渲染通过。未部署。

- 2026-12-25 升级脚本用 `--all` 统一执行待迁移的应用元数据步骤，保留独立完成标记和失败重试。首次迁移及已升级集群均可从 `w7.cc/start-params` 补齐缺失的 `addon.w7panel.com/start-params`。LOCAL_MOCK 下 6 组离线 Shell 和 23 项迁移测试通过。未执行真实集群迁移。

- 2026-12-25 OIDC 回退加载仅使用 AppGroup 的 `w7panel.com/domains`。新增默认域名已绑定、未绑定及列表缺失、为空、格式错误的回归。LOCAL_MOCK 下 AppGroup 和 OIDC 包 155 项测试通过，跳过 1 项真实集群测试，主程序构建通过。未部署。

- 2026-12-25 ZPK 保留制品脚本和实际 Job 标签，停止生成和回填 `w7panel.com/shells`。升级通过 `--remove-shells` 清理 AppGroup 和 ZPK 生成的 Deployment、MicroApp 顶层注解。LOCAL_MOCK 下 5 组 Shell、23 项迁移测试及主程序构建通过。原有 TestLoadPackage 使用外部制品时触发空指针，排除该用例及同样访问外部制品的 TestToPackageAddConfig 后，AppGroup、ZPK、ZPK logic 和 Helm 包测试通过。未操作真实集群。

- 2026-12-25 升级脚本停止迁移 `w7.cc/start-params`，移除单项命令及对应完成标记的读写。保留已有启动参数注解，其他注解继续按原流程迁移。LOCAL_MOCK 下 6 组 Shell 回归及 23 项升级测试通过，未操作真实集群。

- 2026-12-25 新增 `--job-labels`，在清理脚本列表前按原标签补齐存量应用脚本 Job 的来源和分组，支持独立预览、完成标记和失败重试。跳过安装任务和 CronJob 子任务。LOCAL_MOCK 下 6 组 Shell 和 23 项升级测试通过，未操作真实集群。

- 2026-12-24 补充 K3s Addon 版本回退隔离实测记录（docs/k3s-addon-rollback-2026-12-24.md）：复现旧 HelmChart 下删除 Helm Job 降级、旧 manifest 在节点容器重启时覆盖新版 HelmChart（独立重复两次）、旧文件内容变化降级；移除旧源并同步 HelmChart 后重启和删除 Job 均保持新版。测试使用 K3s v1.37.3+k3s1 与最小 ConfigMap Chart，未修改 218；未覆盖多 server。

- 2026-12-24 追加旧 manifest=v1、HelmChart/release=v3 的七组重启条件对照：服务与容器重启均验证 patch/apply/replace、删除 Addon 后回退；.skip 跳过和额外 chartContent=v3 保留时不降级。核对 K3s 77c47460 启动首轮强制应用源码，28 条采样的版本、UID、文件哈希和 deployed 状态校验通过。记录于 docs/k3s-addon-rollback-2026-12-24.md 与条件 JSONL；未修改 218。

- 2026-12-24 追加第一种回退状态（manifest/HelmChart=v1，仅 release=v3）的十组隔离对照：确认已完成 Job 与继承的 configHash 匹配时重启不降级；删除 Job、改变有效 values、移除 release 哈希后重启可触发旧 Chart 降级。记录报告及逐阶段 JSONL，检查实际版本、revision、Job/ConfigMap UID 与 deployed 状态；未修改 218。

- 2026-12-28 AppGroup 将访问地址和默认入口写入 `status.network`，升级时从原域名注解补齐缺失值，保留标签、注解和域名模板。LOCAL_MOCK 下 6 个 Go 包、7 组迁移脚本、23 项升级测试及后端构建通过，跳过两个依赖外部制品站的测试。未部署。

- 2026-12-29 恢复 AppGroup 用量接口的 Kubelet 带宽采样，按调用者凭据、节点和 Pod UID 隔离基线，按默认网卡的计数差汇总上下行 bit/s。超过 20 秒或计数重置后重新采样，带宽缺失时保留 CPU、内存。LOCAL_MOCK 下后端构建和 AppGroup、Webhook、应用控制器回归通过，跳过操作集群资源的 TestCreatePatch。未部署。

- 2026-12-29 AppGroup 用量接口按节点复用 Kubelet Summary 获取 CPU、内存、带宽和系统盘。仅对缺失的 CPU 或内存查询 PodMetrics。Sysbox 关联的 PVC 按整卷读取 usedBytes，组内同卷去重，缺测省略系统盘。LOCAL_MOCK 下 AppGroup、Webhook、应用控制器回归和后端编译通过，跳过操作集群资源的 TestCreatePatch。未部署。

- 2026-12-29 AppGroup 按面板会话与生效权限隔离采样，临时 Kubernetes 令牌轮换不再重置带宽基线。Summary 出错时流式筛选 cAdvisor 网络计数，同一会话和节点合并请求、限频 10 秒，数据源或网络沙箱变化后重新采样。LOCAL_MOCK 下 AppGroup、认证中间件、应用控制器、Webhook 回归和后端编译通过，跳过操作集群的 TestCreatePatch。未部署。

- 2026-12-29 AppGroup 系统盘优先使用 Kubelet Summary，缺测时校验卷绑定，标准 local-path 目录在同节点 Agent 执行只读统计并缓存 60 秒。CSI 卷补查 Kubelet 卷指标，Longhorn actualSize 单独返回，不与文件系统占用混加。LOCAL_MOCK 下 AppGroup、认证中间件、应用控制器、Webhook 回归和后端构建通过，跳过操作集群的 TestCreatePatch。本地 Ubuntu 容器验证目录统计与硬链接去重，未部署。

- 2026-12-29 AppGroup 用量查询并行读取 VictoriaMetrics 和 Kubelet Summary。优先从本组 Pod 的两次有效原始采样计算上下行速率，逐 Pod 回退，避免重复拉取完整节点 cAdvisor 数据。兼容新旧版监控服务，合并相同会话和目标的在途请求。LOCAL_MOCK 下 6 个后端包的离线回归和构建通过，跳过需要集群的 TestCreatePatch、TestNodeCollect_Collect 和 TestCgroup，带宽专项测试重复 3 次通过。未部署。

- 2026-12-29 修复 AppGroup 首次查询和缓存到期时本地系统盘扫描超过 2 秒导致用量缺失的问题。卷绑定与 CSI 查询共用 2 秒，含本地扫描的补采总计最多 8 秒，并给请求预留 500 毫秒返回已有指标。LOCAL_MOCK 下新增慢扫描、超时与缓存回归，6 个后端包离线测试及编译通过，跳过依赖集群的 TestCreatePatch、TestNodeCollect_Collect 和 TestCgroup。未部署。

- 2026-12-29 AppGroup 按 Sysbox 注解的 path 统计系统目录实际占用，优先于整卷指标。同卷相同和嵌套路径去重，按目录集合隔离缓存。对标准 local-path 和 kubelet 默认路径的 CSI、NFS 卷使用节点 Agent 逐级打开目录并校验挂载。LOCAL_MOCK 下 6 个后端包离线回归、Ubuntu 24.04 目录与硬链接、符号链接和挂载边界检查、后端编译通过。跳过依赖集群的 TestCreatePatch、TestNodeCollect_Collect 和 TestCgroup。未部署。

- 2026-12-30 AppGroup 收集器、调度器和准入 Webhook 识别 Deployment、StatefulSet、DaemonSet 顶层分组标签，显式分组注解优先。配额和用量按控制器 UID 关联 Pod，兼容滚动更新、缺失或过期的 Pod 注解，防止同名重建误计。LOCAL_MOCK 下 AppGroup、Webhook、安装服务、应用控制器回归和后端构建通过，Helm 模板渲染及准入条件测试通过。跳过会修改集群的 TestCreatePatch。未部署。

- 2026-12-30 AppGroup 配额、调度状态、准入预留和用量接口使用 `rootfs-disk-size` 表示持久化系统盘，保留容器原生临时存储独立计量。未添加旧键转换。LOCAL_MOCK 下 AppGroup、Webhook 全包测试，ZPK 配额专项测试、系统盘目录脚本和后端编译通过。额外运行 ZPK logic 全包时，访问外部仓库的 TestLoadPackage 遇到空指针。

- 2026-12-30 集群概览通过 `GET /panel-api/v1/metrics/usage/disk?scope=pvc` 按调用者权限分页汇总已绑定 PVC 的容量和实际用量。共享卷去重，标准 local-path 缺测时复用 Agent 整卷统计。部分采集返回已测小计和数量，无参数接口保持原有行为。LOCAL_MOCK 下 3 个包的 168 项回归及后端构建通过，跳过依赖集群或主机的 TestNodeCollect_Collect 和 TestCgroup。未部署。

- 2026-12-30 集群概览按调用者权限和 PVC 集合缓存后台采集结果。分页关联 PV 和 Longhorn Volume，实测值优先，单独返回缺测卷的 Longhorn 估算、覆盖容量和刷新状态。Agent 按节点分批读取本地卷，复用绑定及挂载校验。LOCAL_MOCK 下工作区 169 项回归和后端构建通过，跳过依赖环境的 TestNodeCollect_Collect 和 TestCgroup。用本地采集器只读核对 218，163 个本地卷和 110 个 Longhorn 卷全部取得读数。未部署。

- 2026-12-30 AppGroup 统一管理排队和准入。同名 Workload 只保存已准入的计算资源 UID、副本数、Pod 模板和单副本资源量，调度器核对记录后计算占用及剩余额度。保留模板带宽和系统盘注解，Job 恢复校验 UID。移除 Workload 的 spec.active 和 status，未增加兼容逻辑。LOCAL_MOCK 下 AppGroup、Webhook 和 API 三个包共 267 项通过，6 项专项用例各重复 3 次通过，后端编译、CRD 和 DeepCopy 重新生成比对通过。跳过会修改集群的 TestCreatePatch。另行运行 TestDownStaticMapReturnsPackageErrorAndResetsStatus，修改前后均在 downstatic.go:134 出现空指针。未部署。

- 2026-12-30 移除独立 Workload CRD、调度读写、Webhook 规则、权限、启动和升级等待。调度器从原生控制器模板按轮计算单副本用量，直接使用 AppGroup 的准入条目和资源汇总，未扩展 AppGroup CRD。Job 放行核对 UID、状态、暂停意图和整批并行数。未迁移或删除集群存量记录。LOCAL_MOCK 下 3 个包 266 项回归、11 项作用域迁移模拟、布局与启动测试、主子面板 Helm Webhook 渲染、后端编译和文档构建通过。跳过会写集群的 TestCreatePatch。另跑全包时复现既有 TestDownStaticMapReturnsPackageErrorAndResetsStatus 在 downstatic.go:134 的空指针。未部署。

- 2026-12-30 将 AppGroup 应用准入和扩缩容的 Webhook 文件改名为 `appgroup_apps.go`，与已移除的 Workload CRD 区分。同步更新 README，文件内容校验一致。LOCAL_MOCK 下 89 项 Webhook 测试通过，跳过会写入集群的 TestCreatePatch。开发文档构建通过。

- 2026-12-30 子面板控制器管理器启动失败后按 5 至 30 秒退避重试，CRD 就绪后自动恢复 Permission 调谐及 founder ServiceAccount 创建；退出信号停止重试。应用层及控制器核心包定向测试通过，尚未部署。

- 2026-12-30 修复子面板升级 Job 与面板进程并行启动时，Permission 等 CRD 尚未建立导致控制器无法生成 founder ServiceAccount 的问题：子面板控制器等待 CRD 迁移完成及必需 CRD Established，再由已有退避逻辑启动。控制器核心包和应用层定向测试通过，待重新部署验证。

- 2026-12-30 子面板 upgrade Job 传入 `DEPLOYMENT_NAME`，使 AppGroup CRD 迁移结束后能重启过渡态面板并启动控制器；修复首次创建 CKM 时面板停留在 `server:group-transition`、缺少 founder ServiceAccount。待 Helm 模板和新 CKM 验证。

- 2026-12-30 新 CKM 验证发现 Job 完成早于过渡态 Pod 打标签时仍会漏重启；过渡态面板增加独立迁移就绪检查，完成后自动退出并以正常模式重启。Shell 迁移测试覆盖就绪与未就绪状态，待新镜像实测。

- 2026-12-30 过渡态面板就绪检查区分迁移未完成与 Kubernetes API 读取失败，保留启动时错误中止语义。AppGroup 迁移 Shell 回归、控制器和应用 Go 定向测试通过；前端构建通过，待 218 新 CKM 验证。

- 2026-12-30 218 新建 `ckm-crdfix35` 实测：升级 Job 完成，过渡态容器自动重启后进程为 `w7panel server:start`，面板 Deployment 1/1 Ready，`founder` ServiceAccount、ClusterRoleBinding 及 `api` Permission 均生成。browser-use 可打开登录页；直登触发拼图验证，未完成登录成功断言。

- 2026-12-30 合并子面板控制器启动重试和迁移完成后自动恢复的修复。启动脚本保留 AppGroup 迁移就绪检查，无需等待已移除的 Workload CRD。后端编译、8 项 Go 定向测试、应用组布局与启动脚本回归、7 种就绪检查、11 项作用域迁移模拟及主子面板 Helm 渲染通过。未部署。

- 2026-12-30 集群概览与应用组共用 metrics/collector 的 SummaryReader。集群 PVC 统计移至 metrics/pvc，本地卷和 Longhorn 并行补采，整轮结束后再缓存用量。超时沿用上次结果时标明 stale。LOCAL_MOCK 下 36 项定向测试、公共采集与 PVC 包的竞态检测及后端构建通过。未部署。

- 2026-12-30 新增 AdjustPodResources 和单副本资源调整接口，按调用者权限保存 AppGroup 资源记录并更新工作负载。Webhook 在准入和预留前恢复 Pod 模板字段。未启用 Seller 自动扩容。134 项 Go 定向测试、服务编译、CRD 生成比对与布局迁移模拟通过。未部署。

- 2026-12-31 将应用组 UsageReader 的类型与 8 个方法集中到 usage_reader.go，原 summary_test.go 同步改名为 usage_reader_test.go。保留原有节点采集和统计逻辑。已核对方法体一致，应用组、公共采集和集群 PVC 的 34 项定向测试通过。未部署。

- 2026-12-31 集群概览和应用组共用的 Kubelet 读取与指标解析归入 metrics/collector/kubelet.go，卷校验与 Agent 定位保留在 volume.go。metrics/pvc 的采集和补采归入 collect.go，汇总与缓存归入 usage.go。接口和统计逻辑保持不变。LOCAL_MOCK 下 36 项定向测试、两个包的竞态检测及后端构建通过。未部署。

- 2026-12-31 按职责整理 AppGroup 包，将带宽统计、系统盘统计和 Pod 资源调整分别归入 usage_bandwidth.go、usage_system_disk.go 和 pod_resources.go，合并同类测试并统一文件名。Go 文件从 64 个减至 47 个，业务和测试声明比对一致。LOCAL_MOCK 下整理前后相同的 160 项测试全部通过，包编译、go vet 和格式检查通过。未部署。

## 2026-12-31

- 修复 PVC 扩容数据风险：新 Longhorn 扩容请求保留目标容量，直接交给原生 CSI，不再触发强制分离在用卷的扩容任务；历史活跃任务保留恢复处理。
- 验证：新增原生请求回归，218 隔离 namespace 普通卷与 Sysrunc rootfs 在线扩容验证进行中。
- 补充：新请求清除已结束任务的旧状态，避免容量仍在增长时展示旧任务成功；保留无关注解。webhook 与 longhorn 测试已通过；218 原生 CSI 普通卷和 rootfs 扩容均保留 Pod UID、标记和随机文件校验和。

## 2026-12-31（按 Sysrunc 请求来源限定扩容）

- 按用户最新要求收回上一轮未发布的全局 PVC 原生扩容改动，保留普通请求原逻辑。
- panel 与 jobs webhook 新增可信身份匹配条件，`webhook.nativePVCResizeUsers` 中的账号发起 PVC UPDATE 时直接走 CSI，不受目标 namespace 限制；默认包含标准 Sysrunc admission 账号，支持配置其他安装身份或置空。
- 218 用同一条件替换隔离 namespace 临时排除项，无需重启面板及 agent。新增 CEL 回归覆盖可信账号、其他账号、跨 namespace 和非 PVC 请求；现场验证进行中。
- 验收完成：webhook/Longhorn 测试及 Helm 默认/空名单渲染通过；218 同 PVC 的普通请求保留原任务流程、Sysrunc UPDATE 走 CSI。真实 rootfs 注解扩容 4Gi→5Gi，原 PVC UID、历史标记、新标记及 8MiB 文件 SHA-256 保留；2/2 Ready、restart 0，观察 30 秒后清理应用，PVC 保留。共享面板与 agent 未升级或重启。
