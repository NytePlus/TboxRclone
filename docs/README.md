# TboxRclone 文档

第一次使用先完成[只读配置](user/getting-started.md#配置个人空间)。准备开启写入时，先了解[哪些操作会删除旧目标](user/operations.md#webdav-删除与覆盖)。遇到中断请保留原文件和状态目录，按[恢复指南](user/operations.md#查看和恢复未决操作)处理。

## 使用

| 要做的事 | 文档 |
|---|---|
| 安装、配置个人空间、在服务器间复制并核对文件 | [上手指南](user/getting-started.md) |
| 挂载 Finder、续期凭据、处理删除和上传中断 | [运行与恢复](user/operations.md) |
| 配置写入权限、上传上限、校验、并发和超时 | [配置参考](user/configuration.md) |

## 设计

| 要了解的问题 | 文档 |
|---|---|
| 云盘、客户端和用户各自负责什么 | [产品边界](design/product-boundaries.md) |
| rclone、适配器、操作层和 HTTP 客户端如何分工 | [架构与复用](design/architecture.md) |
| 如何处理并发冲突、暂存、断点续传和结果未知 | [可靠性设计](design/reliability.md) |
| 交大云盘有哪些接口，哪些请求能重试 | [交大云盘接口](design/api.md) |
| 定制 rclone 改动、回归测试与上游合并请求 | [rclone 定制分支](design/rclone-fork.md) |

## 测试

- [离线门禁与 WebDAV 契约](testing/rclone-tests.md)使用模拟云盘。
- [系统验收](testing/verification.md)定义真实 Finder 与挂载端的操作、证据和准入要求。[验收清单](testing/test-manifest.json)索引 25 个场景，[子例表](testing/acceptance-cases.json)列出必测分支。
- [故障注入](testing/fault-proxy.md)说明如何制造断网、响应丢失及慢网络。
- [性能测试](testing/performance.md)单独衡量吞吐和资源占用。

原始证据与生成报告保存在仓库根目录的 `evidence/`。清单中的通过记录只适用于对应版本和测试条件。
