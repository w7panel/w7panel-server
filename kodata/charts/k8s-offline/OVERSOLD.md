# Agent Webhook 与节点超卖

默认由 Agent 的 HTTPS `9444` 同时处理面板 `/mutate` 和可选的 `/mutate-oversold`。面板控制器仍由面板进程运行。`oversold.enabled=true` 仅在主集群生效，需要 Agent DaemonSet。节点管理 → 超卖管理列出每个节点的 `status.allocatable` 资源，可分别设为 100–200%；仍使用当前账号的 Node `list`、`get`、`patch` 权限。保存后等待 kubelet 上报。设备、大页和 Pod 数量的放大只改变调度额度，不增加真实资源，也不改变 kubelet 限制。

## 已有面板升级

Helm 直接管理 `<fullname>`、`<fullname>-crd` 和 `<fullname>-jobs`，主集群启用超卖时还管理 `<fullname>-oversold`。安装和升级需使用配套面板镜像并保留 Helm Hooks。Job 验证目标 TLS 就绪后启用新注册，再清理旧的 `<fullname>-webhook`、`<fullname>-crd-webhook` 和 `<fullname>-webhook-jobs`。改名期间面板规则会短时重叠，以保留 AppGroup 准入保护。旧的 `<fullname>-agent-oversold.<namespace>` 先停用再切换，节点超卖注解无需改动。若切换或清理失败，检查 Job 日志后用相同配置重试。

已切换到 Agent 的面板可直接用 `webhook.agentMode=agent` 升级。尚未切换的面板保留原有 `oversold.enabled` 值，并用同一版本依次执行：

1. `webhook.agentMode=stage`：保留旧准入目标，预先部署新 Agent Service 和证书。确认 Agent DaemonSet 滚动更新完成，`<fullname>-agent-webhook` 有就绪端点，且从集群内用对应 CA 验证 `https://<fullname>-agent-webhook.<namespace>.svc:9444/readyz` 返回 200。
2. `webhook.agentMode=cutover`：保留旧监听，Chart 的 Webhook Job 验证新 Agent 的 TLS 后，将已有的 MutatingWebhookConfiguration 原地改指向新 Service。确认 `<fullname>`、`<fullname>-crd` 和 `<fullname>-jobs`（启用面板准入时），以及 `<fullname>-oversold`（启用超卖时）的 `clientConfig` 均指向 `9444` 且有 CA。用服务端 dry-run 验证 AppGroup 和 kubelet Node 状态更新。仅 Helm Pod 就绪不足以确认切换成功。
3. `webhook.agentMode=agent`：移除旧监听、Service 端口和由 Helm 创建的旧证书。最终模式下 Agent 的两个 handler 共用同一个监听，无需重复注册超卖规则。

默认 TLS 使用已有的 cert-manager issuer 和 cainjector。关闭 `webhook.certManager.enabled` 时，统一端点改用由面板预配的自签名 Secret；需保留旧超卖监听的中间阶段仍沿用其原 cert-manager 证书。子面板由子集群自身的 Helm release 管理三条注册，使用 release 命名空间中的自签名 TLS Secret。普通规则只监听 certificates、pods、ingresses、secrets，CRD 规则只监听 microapps、sites，另保留 AppGroup 准入。子面板不安装超卖 Webhook 或面板 Webhook 的 cert-manager Certificate。

回滚到 1.1.115 时，在同一集群、同一 release 下，从当前三条面板注册复制 `webhooks` 和 Helm 所有权及 CA 注入注解，先恢复旧名称，确认它们的目标和 CA 有效后再回滚。执行前核对旧对象归属，避免覆盖其他 release 的配置。旧 Chart 的 Job 会重新同步原有规则，短暂重叠期间两套面板规则继续保护准入。

回滚端点：先用同版本回到 `stage`，等待旧面板和旧 Agent 服务就绪，验证原有配置指回旧目标后，再回滚镜像。旧超卖副本重建时可能短暂放行节点上报。回滚到 1.1.115 之前的 Chart 时，先在当前 Chart 上用 `oversold.enabled=false` 完成一次升级来移除新超卖注册，随后由旧 Chart 恢复其原有注册，避免两个规则同时处理同一次 Node 状态更新。回滚到仅支持 CPU/内存的版本前，先将其它资源恢复到 100%，等待其 `applied` 记录消失，再回滚镜像。

## 从独立的 `w7panel-oversold` 切换

1. 备份旧 Helm release 的配置，记录旧超卖 `MutatingWebhookConfiguration`，并确认只有一份生效的 `oversold.w7panel.w7.com` 规则。新版本默认不开启超卖，可以先完成面板 Webhook 升级，旧服务仍处理配置。
2. 停用旧超卖 Webhook 的注册后再开启 `oversold.enabled=true`。保留节点上的 `oversold.w7panel.w7.com/ratio` 和 `oversold.w7panel.w7.com/applied` 注解，不要重置比例。切换期间 kubelet 正常上报，但可分配量可能短暂回到未放大的值。
3. 确认新超卖 Webhook 的 CA 已注入、Service 有就绪端点且只剩一份超卖准入规则。等待 kubelet 下一次更新 Node 状态，核对页面的生效状态及 `status.allocatable`，再卸载旧 Helm release。

迁移回滚：先停用新注册，再恢复旧 release 的准入注册，保留节点注解。若要**停用功能**而非切回旧实现，先在界面恢复每个节点到 100%，确认可分配量已恢复且 `applied` 注解消失，再关闭 Webhook。
