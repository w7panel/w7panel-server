# K3s Addon 版本回退复现（2026-12-24）

工单：https://www.tapd.cn/tapd_fe/62789787/story/detail/1162789787001016499

## 环境与范围

按相邻 w7panel 仓库的 `w7panel-installer-test` 技能，创建专用 privileged systemd Docker 容器，运行 K3s `v1.37.3+k3s1`、klipper-helm `v0.14.0-build20261106`，使用 fuse-overlayfs。节点 Ready。重启指专用节点容器重启、systemd 自动启动 K3s，不是物理服务器断电。未操作 218 集群。

使用最小 Helm Chart `rollback-probe` 的 `1.0.0`、`3.0.0` 两个包，只渲染一个 ConfigMap，其 `data.version={{ .Chart.Version }}`，排除镜像拉取、业务初始化和应用安装失败的干扰。HelmChart 位于 kube-system，release 位于 rollback-probe；failurePolicy=reinstall，forceConflicts=false。

## 结果

| 起始状态 | 操作 | 结果 |
| --- | --- | --- |
| manifest=v1、HelmChart=v1，直接 Helm 升级使 release=v3 | 重启节点容器 | 本次保持 v3，revision 2 |
| 同上 | 删除已完成的 helm-install Job | **降至 v1**，revision 2→3；新 Job 执行 helm upgrade --version 1.0.0 |
| manifest=v1、HelmChart=v3、release=v3 | 删除已完成的 helm-install Job | 保持 v3，revision 4→5 |
| manifest=v1、HelmChart=v3、release=v3 | 重启节点容器 | **降至 v1**，revision 5→6；独立重复为 12→13，均复现 |
| manifest=v1、HelmChart=v3、release=v3 | 给旧文件增加 YAML 注释 | **降至 v1**，revision 7→8 |
| manifest=v1、HelmChart=v3、release=v3 | 单独删除 Addon，独立观察 120 秒 | 未回退，仍为 v3、revision 14 |
| 移除旧 manifest 和对应 Addon，并将 HelmChart/release 升到 v3 | 重启节点容器，再删除 Helm Job | 均保持 v3，revision 9→10 |

上述降级过程中 ConfigMap UID 始终为 `4d6efbf3-82ce-47ab-9042-5eb143ee4f4a`；记录到的是 Helm upgrade 降级，未观察到 uninstall/install。

第一轮顺序测试中，重启已经使版本降回 v1，紧接着删除 Addon 的采样不能证明删除 Addon 单独触发了回退。另行从 v3 状态独立删除 Addon，等待 120 秒未降级，脚本的预期降级等待超时，随后采样仍为 v3。此项本轮未复现，不将它写为已确认触发条件。

逐阶段采样见 [JSONL 记录](k3s-addon-rollback-2026-12-24.jsonl)。原始脚本及 Job、K3s 日志保存在本机 `/tmp/k3s-rollback-20261224/`。专用容器和本轮拉取镜像在取证后清理。

## 重启回退的独立证据

重启前 HelmChart 与 ConfigMap 均为 3.0.0，release revision 12 为 deployed。仅重启容器后，两者均为 1.0.0，revision 13 为 deployed。磁盘 manifest 的 SHA-256 前后相同：

```text
690a95b53c9b2ddc55e54c27e22fe7a440a7f543df069534095e8b6e5b7a6ccc
```

K3s 日志（UTC）：

```text
2026-12-24 02:22:33 Applying manifest at "/var/lib/rancher/k3s/server/manifests/rollback-probe.yaml"
2026-12-24 02:22:33 Applied manifest at "/var/lib/rancher/k3s/server/manifests/rollback-probe.yaml"
2026-12-24 02:22:34 Applying HelmChart from https://%{KUBERNETES_API}%/static/charts/rollback-probe-1.0.0.tgz using Job kube-system/helm-install-rollback-probe
```

该 Job 日志包含：

```text
helm upgrade --namespace rollback-probe --create-namespace --version 1.0.0 rollback-probe https://10.153.0.1:443/static/charts/rollback-probe-1.0.0.tgz ...
```

因此旧 manifest 即使内容未变化，也不能作为不会在重启后生效的保证。本轮成功复现了此前 12-22 真实 w7panel-offline 测试未复现的重启触发；两轮 Chart、配置和环境状态不同，不将单次未复现解释为不会发生。

## 复现方法

在隔离 K3s 的 static/charts 中放入同名 Chart 的 1.0.0 和 3.0.0 包。最小模板为：

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: rollback-probe
data:
  version: {{ .Chart.Version | quote }}
```

将下列文件保存到节点的 `/var/lib/rancher/k3s/server/manifests/rollback-probe.yaml`，等待安装 Job Complete、release deployed：

```yaml
apiVersion: helm.cattle.io/v1
kind: HelmChart
metadata:
  name: rollback-probe
  namespace: kube-system
spec:
  chart: https://%{KUBERNETES_API}%/static/charts/rollback-probe-1.0.0.tgz
  version: 1.0.0
  targetNamespace: rollback-probe
  createNamespace: true
  failurePolicy: reinstall
  forceConflicts: false
```

复现删除 Job 降级：仅用 Helm 将 release 升至 3.0.0，保留 HelmChart 为 1.0.0；删除 `kube-system/helm-install-rollback-probe` Job，检查新 Job 日志与 ConfigMap 版本。

复现重启降级：通过 API 将 HelmChart 的 `spec.chart` 和 `spec.version` 改为 3.0.0，等待 release 也成为 3.0.0，保留磁盘旧文件不变；重启专用节点容器，检查 K3s ApplyingManifest 事件、新 Job 和 ConfigMap。

## 升级含义

必须同时考虑磁盘 manifest、API 中 HelmChart 和实际 Helm release 三层版本。只升级 release，旧 HelmChart 仍可通过 Job 重建使其降级；只更新 HelmChart，旧 manifest 仍可通过重启或文件重新应用覆盖它。

若继续使用 K3s 管理，所有 server 节点的 manifest 应同步到目标版本。若移除旧磁盘声明，应先移除各 server 上的旧 manifest，再处理对应 Addon，并确保保留的 HelmChart 与 release 均指向目标版本。本轮验证了后一方式在重启和删除 Job 后保持 v3；尚未覆盖多 server 交叉应用。

防止版本回退无需删除应用 CRD。删除 HelmChart 会进入卸载路径，不能把它当成保留应用的普通升级清理步骤。本轮未验证将 release 完全移交其他控制器的流程。

## 追加排查：旧文件 v1，HelmChart 和 release 均为 v3

另建隔离节点 `w7panel-rollback-conditions-20261224`，只研究这一初始状态。七个独立 release 都先通过磁盘 manifest 安装 v1，再在 API 中升级至 v3。每轮重启前确认全部 release 为 v3/deployed、安装 Job Complete，磁盘文件保持 v1。分别执行 `systemctl restart k3s` 和整个节点容器 `docker restart`，两轮之间将各 HelmChart/release 恢复为 v3。

| 区别条件 | 重启 K3s 服务后 | 重启节点容器后 |
| --- | --- | --- |
| 用 merge patch 更新 HelmChart URL/version | HelmChart=v1，release=v1 | HelmChart=v1，release=v1 |
| 用 kubectl apply 更新 HelmChart | HelmChart=v1，release=v1 | HelmChart=v1，release=v1 |
| 用 server-side apply + force-conflicts 更新 HelmChart | HelmChart=v1，release=v1 | HelmChart=v1，release=v1 |
| 用 replace 更新并移除旧 objectset 注解/标签 | HelmChart=v1，release=v1 | HelmChart=v1，release=v1 |
| 升到 v3 后，仅删除 Addon，旧文件仍在 | Addon 重建，HelmChart/release=v1 | Addon 重建，HelmChart/release=v1 |
| 旧文件旁存在同名 `.skip` 标记 | HelmChart/release 保持 v3，revision 不变 | HelmChart/release 保持 v3，revision 不变 |
| 升级时额外写入 v3 `spec.chartContent`，旧 manifest 不含该字段 | URL/version 回到 v1，chartContent 保留，release 仍为 v3 | 同左 |

前五组两种重启均回退，未发现随机性。所有组的磁盘 manifest 哈希在重启前后相同。各 ConfigMap UID 保持不变。

`.skip` 的精确命名是 `<完整文件名>.skip`：本轮为 `rc-skip.json.skip`，若原文件为 `app.yaml`，则应为 `app.yaml.skip`。它使该文件不进入应用流程，和会主动删除资源的 `--disable` 含义不同。

`chartContent` 组不能只看 `spec.version` 判断实际版本。旧文件重应用时保留了此前额外加入、而旧 manifest 未管理的 chartContent 字段。Job 先 base64 解码包，再运行：

```text
CHART=/tmp/rc-content.tgz
helm upgrade ... --version 1.0.0 rc-content /tmp/rc-content.tgz ...
```

这个本地包实际是 3.0.0，因此即使 version 字段变成 1.0.0，release 和 ConfigMap 仍为 3.0.0。该结果不表示旧文件已经失效，也不建议把保留旧文件、依赖 chartContent 覆盖作为升级方案。

### 与实际运行版本对应的源码

已核对 K3s 二进制对应提交 `77c47460`，该提交的 `pkg/deploy/controller.go` 与本地源码内容相同：

- `watcher.start`（约 97 行）：每次启动设置 `force := true`。
- `listFilesIn`（约 133–168 行）：先处理 `.skip`；首轮忽略 mtime 缓存，调用 `deploy(path, !force)`。
- `deploy`（约 245 行）：只有 `compareChecksum=true` 才因 checksum 相同跳过，启动首轮不满足此条件。
- 之后 `WithOwner(&addon).Apply(objects)` 将磁盘对象重新应用到 API。
- 该 K3s 依赖 helm-controller `v0.17.11`，其 HelmChart `ChartContent` 字段明确优先于 chart URL/version。

因此“文件没有改过”“Addon checksum 没变”“升级时用了 server-side apply”“已删除 Addon”都不能阻止本次版本启动时的旧文件重新应用。

本轮确认的不回退条件是旧文件被 `.skip` 跳过，或实际生效的新版本 chartContent 保留并覆盖旧 URL。前一轮还验证了移除旧文件后的重启保持 v3。若现场没有这些条件却未回退，应分段检查是否启动了读取该目录的 K3s server、是否有 ApplyingManifest、HelmChart 实际生效的包来源、新 Helm Job 是否执行成功，以及是否有其他控制器再次写回 v3；不能仅凭 release 暂时为 v3 判定旧声明已失效。多 server、agent-only 重启和现场当时状态未在本轮复现，不能断言它们解释了此前那次未回退。

逐阶段记录见 [条件对照 JSONL](k3s-addon-rollback-conditions-2026-12-24.jsonl)。完整矩阵脚本及原始日志在 `/tmp/k3s-rollback-conditions-20261224/`。

## 追加排查：旧文件和 HelmChart 均为 v1，仅 Helm release 升到 v3

本轮“第一种情况”定义为：磁盘 manifest=v1、API HelmChart=v1，通过 `helm upgrade` 单独把实际 release 升到 v3。使用独立容器 `w7panel-rollback-first-20261224`，K3s v1.37.3+k3s1、helm-controller v0.17.11、最小 ConfigMap Chart。10 组分别安装 v1，等 Job Complete，再直接升级 v3，基线均为 v3/deployed、revision=2。没有修改 218。

### 核心原因

实测直接 Helm 升级后，最新 release Secret **继承旧 `helmcharts.helm.cattle.io/configHash` 标签**。helm-controller 的 `getJobAndRelatedResources`（chart.go 约 638–668 行）在以下条件同时满足时返回 ErrSkip：

1. `helm-install-*` Job 有 `Complete=True`；
2. 最新 release 标签 `status=deployed`；
3. 最新 release 的 `configHash` 与当前 HelmChart/HelmChartConfig/values 计算出的哈希匹配。

此判断没有直接比较 release 的实际 Chart 版本与 HelmChart.spec.version。因而外部 Helm 升级到 v3，仍可能被视为旧 v1 配置已经处理完成。它解释了本轮“不回退”的原因，但不是安全的升级完成状态；一旦旧声明再次执行，仍会降级。

### 对照结果

| 操作或状态 | 实测结果 |
| --- | --- |
| 保持已完成 Job、匹配哈希，只重启 K3s 服务 | 保持 v3，revision 与 Job UID 不变 |
| 仅删除已完成 Job 的 Pod，保留 Job | 保持 v3，随后服务重启仍保持 v3 |
| 旧 manifest 仅追加空白，解析出的对象不变 | 保持 v3；第一种情况中 API HelmChart 本来就是 v1，重应用没有造成有效配置改变 |
| 仅增加 HelmChart 普通 metadata 注解 | 保持 v3，随后服务重启仍保持 v3 |
| 仅删除 Addon、旧文件保留，再重启服务 | Addon 重建，release 保持 v3；与第二种情况 API 原本为 v3 的结果不同 |
| 修改 HelmChart.spec.valuesContent，Chart 仍指向 v1 | 无需重启即回退 v1，revision 2→3、新 Job UID |
| 删除已完成的 `helm-install-*` Job | 无需重启即回退 v1，revision 2→3、新 Job UID |
| 删除磁盘 manifest，但保留 API v1 HelmChart，再删除 Job | 仍回退 v1；删除文件不等于停止 HelmChart 控制器 |
| 给旧文件加 `.skip`，但保留 API v1 HelmChart，再删除 Job | 仍回退 v1；`.skip` 只阻止磁盘文件应用 |
| 移除最新 release Secret 的 configHash 标签，已完成 Job 保留 | 操作后观察 60 秒仍 v3；重启 K3s 服务后回退 v1、revision 2→3、新 Job UID |

以上降级组 Job 日志均为 `helm upgrade ... --version 1.0.0 ... rollback-probe-1.0.0.tgz`，ConfigMap UID 保持不变，没有观察到 uninstall/install。不能把版本回退与卸载重装混为一谈。

### 如何定位现场差异

对第一种状态，重启前后应同时保存 HelmChart、对应 Job（UID、Complete 条件、模板 configHash）、最新 release Secret 的标签（revision/status/configHash）、`helm list/history` 与新 Job 日志。Job 模板哈希格式为 `SHA256=<64位>`，release 标签保存去掉前缀后截断至 63 位的值，不能直接比较两个原始字符串。

这组实验证明：同样是“manifest=v1、release=v3”，是否保留已完成 Job、最新 release 是否仍携带匹配的配置哈希、有效 Helm 配置是否改变，会产生不同结果。现场仍需用实际资源和日志核对，不能仅凭这两个版本号判定触发原因。

只删 manifest/Addon 或清理 Job 不足以安全升级。应同步磁盘源与 API HelmChart 的有效 Chart/values 到目标版本，再核对实际 release；若移除旧磁盘源，也应处理 API 中遗留的旧版本声明。删除 HelmChart 会触发卸载，不能直接当作无损清理操作。应用 CRD 无需因本问题统一删除。

### 整个节点容器重启的独立验证

先将十组 release 全部直接恢复为 v3，保持已完成 Job 和匹配哈希，再重启节点容器：十组均保持 v3，重启前后的 revision 和 Job UID 均不变。

为排除“在重启前已经后台降级”，另临时通过 `--disable-helm-controller` 停用本测试节点的 Helm 控制器，保留 API 服务，准备三个状态；采样确认全部 release 仍为 v3。随后恢复原服务参数并重启整个节点容器：

| 重启前状态（HelmChart 均为 v1） | 重启后的实际 release | revision | Job |
| --- | --- | --- | --- |
| Job Complete，release configHash 匹配 | 保持 v3 | 3→3 | UID 不变 |
| 删除 Job，release configHash 仍匹配 | 回退 v1 | 4→5 | 重建 |
| Job Complete，删除 release configHash 标签 | 回退 v1 | 4→5 | UID 改变 |

这三组只用于构造可控初始条件，未断言现场曾停用控制器。最新两个降级 Job 均执行 v1 的 `helm upgrade`，未执行 `helm uninstall`；三组 ConfigMap UID 均未改变。哈希缺失已经分别在服务重启和整个容器重启中复现降级。

本轮共保存 56 条逐阶段采样：[第一种状态 JSONL](k3s-addon-rollback-first-2026-12-24.jsonl)。版本、revision、Job UID、ConfigMap UID 与 deployed 状态断言通过。脚本、完整对象和 Job 日志在 `/tmp/k3s-rollback-first-20261224/`。本轮限于单 server 最小 Chart，不代表全量面板、物理断电或多 server 验收，也不能直接证明历史现场的具体触发操作。
