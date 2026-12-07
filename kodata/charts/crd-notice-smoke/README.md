# CRD 提示测试 Chart

仅用于在隔离的测试应用中验证面板的安装、更新和卸载提示。Chart 定义 4 个 `crd-notice-smoke.w7panel.test` CRD，超过提示框默认展示的 3 条；ConfigMap 用于确认 Helm 版本。

先安装 0.1.0 包，再安装 0.2.0 包。0.2.0 为 Alpha 的 `spec.note` 增加 schema，预期更新预检只列出 Alpha。卸载时选择删除 CRD，预期 4 个 CRD 与测试自定义资源都消失；取消勾选时，预期保留 CRD 和自定义资源。不要在已有业务 CRD 上运行此测试。
