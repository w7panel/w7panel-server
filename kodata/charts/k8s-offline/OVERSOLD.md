# 节点超卖迁移

`oversold.enabled=true` 在主集群的面板 Agent 上开启 CPU/内存超卖准入，需要 Agent DaemonSet、cert-manager（含 cainjector）和 `webhook.certManager.issuer` 指定的已就绪签发器。节点管理 → 超卖管理 使用当前账号的 Node `list`、`get`、`patch` 权限。主面板已有的 `/mutate` 不变。

## 从独立的 `w7panel-oversold` 切换

1. 备份旧 Helm release 的配置，记录旧超卖 `MutatingWebhookConfiguration`，并确认只有一份 `oversold.w7panel.w7.com` 规则。新版本默认不开启超卖，可以先升级面板验证界面，旧服务仍处理配置。
2. 停用旧超卖 Webhook 的注册后再开启 `oversold.enabled=true`。保留节点上的 `oversold.w7panel.w7.com/ratio` 和 `oversold.w7panel.w7.com/applied` 注解，不要重置比例。切换期间 kubelet 正常上报，但可分配量可能短暂回到未放大的值。
3. 确认新超卖 Webhook 的 CA 已注入、Service 有就绪端点且只剩一份超卖准入规则。等待 kubelet 下一次更新 Node 状态，核对页面的生效状态及 `status.allocatable`，再卸载旧 Helm release。

迁移回滚：先停用新注册，再恢复旧 release 的准入注册，保留节点注解。若要**停用功能**而非切回旧实现，先在界面恢复每个节点到 100%，确认可分配量已恢复且 `applied` 注解消失，再关闭 Webhook。
