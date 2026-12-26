# SJTU 后端与 rclone 的分工

本文记录 [#19](https://github.com/NytePlus/TboxRclone/issues/19) 的实现和验证边界。对照版本为 [rclone-tced-oot 的 tced.go，4fd54c4](https://github.com/Young-Lord/rclone-tced-oot/blob/4fd54c4834d757c467e2900e7ee4e63ae9254066/backend/tced/tced.go) 和 [本仓库固定的 rclone](https://github.com/NytePlus/rclone/tree/ceca990657c5a41edf078aa5dd544633f04dd459)。适用条件为单个受控写入客户端、同一个私有状态目录和所有权登记目录，详见[并发契约](concurrency-contract.md)。

## 代码分工

| 组件 | 回答的问题 | 具体职责 |
|---|---|---|
| rclone | 用户想执行什么文件操作？ | 处理 CLI、WebDAV 和 VFS 请求，调用文件系统接口 |
| [`backend/sjtu`](../backend/sjtu) | 如何将 rclone 的文件操作转换成交大云盘操作？ | 注册后端，转换配置、路径、Range 和长度提示，返回 rclone 对象、错误和重试标记 |
| [`internal/sjtu`](../internal/sjtu) | 如何可靠、高效地完成这项云盘操作？ | `Drive` 选择上传方式，核对文件版本，管理路径占用、并发额度和写入范围，协调 Journal、传输和恢复 |
| [`internal/sjtu/smh`](../internal/sjtu/smh) | 具体应该向交大云盘发送什么 HTTP 请求？ | 构造并发送请求，处理令牌、签名、分页和异步任务，校验响应格式、范围及 ETag |

这四项职责在同一进程内完成。适配器向 `Drive` 传入已经编码的完整云盘路径。不同 rclone remote 即使指向不同子目录，只要属于同一云空间，就共享进程内的路径占用和并发额度。

- **上传**由 [`Object.Update`](../backend/sjtu/object.go) 解析长度提示，交给 [`Drive.Upload`](../internal/sjtu/upload.go) 选择流式或持久化路径。后者在读取正文前取得写入权限和路径占用，调用 `journal` 与 `transfer`，最后返回云端元数据。
- **移动和复制**由 [`operations.go`](../backend/sjtu/operations.go) 转换源和目标。操作层同时占用两个路径，按操作类别[核对版本](../internal/sjtu/version.go)，再调用 SMH 原生接口。适配器决定返回哪种 rclone 错误，以免失败后意外回退。
- **删除**由 [`Drive.Remove` 和 `Drive.Rmdir`](../internal/sjtu/delete.go) 逐项保存删除意图和回执。原生 `Drive.Purge` 适用独立的递归回收策略。详见 [Journal 的范围](product-boundaries.md#journal-的范围)。

## 功能与入口

| 功能 | 如何使用 | 限制 |
|---|---|---|
| [#14](https://github.com/NytePlus/TboxRclone/issues/14) 空间用量 | `tboxrclone about sjtu:` 或添加 `--json` | 使用当前空间的计数。缺失值和无限配额没有可报告的字节上限。真实的 0 会保留 |
| [#15](https://github.com/NytePlus/TboxRclone/issues/15) MIME | `Object.MimeType`、WebDAV PROPFIND | 只读元数据。无有效提示时使用 rclone 的文件名规则 |
| [#12](https://github.com/NytePlus/TboxRclone/issues/12) 同空间文件复制 | 同一配置的 `copy`、`copyto` 可调用 `Fs.Copy` | 需要 `lab_writes`，替换还需要 `lab_overwrite`。WebDAV COPY 仍使用原有流式路径 |
| [#13](https://github.com/NytePlus/TboxRclone/issues/13) 整目录移到回收站 | CLI purge 使用 `Fs.Purge`，WebDAV 目录覆盖由 VFS 逐项删除 | 原生 purge 需要 `lab_writes`、`lab_delete`、`lab_purge` 全部开启。WebDAV 预删除不检查 `lab_purge`。完整 CLI 提供上游 purge 命令，SJTU 仍受后端回收保护约束 |

容量来自 [SMH 空间用量接口](https://intl.cloud.tencent.com/zh/document/product/1283/75424)。只接受与配置精确匹配的单一空间。解码后保留字节整数，`null` 容量与字段缺失在 SMH 层分开表示。不给未知的空闲量补零，也不通过总量减去已用量推算。认证失败和网络错误直接报告。

文件类型取自列表与详情中的 `contentType`。Go 的 MIME 解析器会检查并规范化类型及参数。空值、通配符、换行、无效类型和通用二进制提示会回退到 `fs.MimeTypeFromName`。列表不会额外逐个查询文件。更新成功后使用新元数据。GET 和 HEAD 由上游根据扩展名或内容推断类型。

## 复用决策

| 关注点 | 采用的实现 | SJTU 仍负责的检查 |
|---|---|---|
| HTTP 控制请求 | [rclone lib/rest](https://github.com/rclone/rclone/blob/b93b73bcb08fc981fac11b24218aaf205eb0c656/lib/rest/rest.go) 的请求构造和发送 | 按段转义、个人空间凭据、禁用重定向和请求体重放、限制响应大小、清洗错误、解析业务状态和数组 |
| 节流与重试 | [lib/pacer](https://github.com/rclone/rclone/blob/b93b73bcb08fc981fac11b24218aaf205eb0c656/lib/pacer/pacer.go) 的 `CallNoRetry` | 同一 SMH 客户端内的控制请求共享节奏。429 与 503 触发退避。仅 GET、HEAD 的瞬时传输错误使用既有只读重试预算，数据分片续签和恢复另行判断 |
| 文件名和范围 | `encoder.MultiEncoder`、`RangeOption.Decode` 和 `SeekOption` | 保留原始编码和路径边界。路径占用按 Unicode 折叠及 NFC 取比较键。响应必须符合请求的版本、206、Content-Range 和字节数 |
| 认证和数据面 | 复用现有 SMH 个人空间令牌刷新和签名传输 | 控制面令牌与数据面请求隔离。授权失败使原令牌失效，写请求只发送一次。日志不保存临时签名、授权头或完整请求 URL |
| 分片 | 可选流式路径复用 [lib/multipart.UploadMultipart](https://github.com/rclone/rclone/blob/b93b73bcb08fc981fac11b24218aaf205eb0c656/lib/multipart/multipart.go) 的读取、缓冲池及并发控制 | 由私有适配器处理 SJTU 一基分片号、批量签名与续签。后端未向外开放绕过路径占用和持久化意图的 `OpenChunkWriter` |
| 原生移动和改名 | 后端提交一次 SMH 文件或目录移动 | 核对路径、源类型、覆盖策略和任务结果，不下载源、不做 tar。`treebackup` 只用于旧版日志和独立验收 |
| rclone 版本 | 通过 go.mod 的 replace 固定 [NytePlus/rclone](https://github.com/NytePlus/rclone/tree/ceca990657c5a41edf078aa5dd544633f04dd459) | 保留 github.com/rclone/rclone 导入路径。固定提交 [ceca990](https://github.com/NytePlus/rclone/commit/ceca990657c5a41edf078aa5dd544633f04dd459) 基于上游 8c74101。伪版本前缀 v1.75.1-0 由 fork 可见的祖先标签决定 |

## 三种上传模式

在已有的 `[sjtu]` 配置中选择 `upload_mode`。现有配置无须迁移。切换前处理完未决操作，确保有权重新提供流式上传的原始数据。

| 模式 | 选择条件 | 本地资源与中断恢复 |
|---|---|---|
| `durable`，默认 | 所有输入 | 保存完整可校验的本地内容和分片进度。可在新的进程中恢复未提交会话 |
| `simple` | 已知长度的新文件，1 字节至 1 MiB | 使用一次签名 PUT。输入直接交给传输层，签名不能续期。失败后可能需要重新提供整个文件 |
| `multipart` | 已知长度且非空的新文件 | 按窗口发送，默认 4 片 × 4 MiB，每个上传最多 64 MiB 的逻辑分片窗口。内存池、协议缓冲及回读另计。进程重启后无法自行补发缺失分片 |

所有模式都检查 `max_upload`。空文件、长度未知、已有目标以及超出简单上传阈值的 `simple` 输入都保留持久化流程。WebDAV 的预期长度只对对应实例和路径有效，仍须核对输入实际结束位置。出现错误时不会自动改换模式或重复初始化。1 MiB 是本项目实验阈值。依据为 [SMH 简单上传协议](https://cloud.tencent.com/document/product/1339/71132) 与本仓库[简单上传不能续签的实测](api.md#8-小文件恢复和创建竞争的部署结论)。本次未验证交大云盘简单上传的最大文件大小。

两种流式模式在读取前保存意图，取得会话后保存标识，在输入顺序上计算 SHA-256。即使最后一次读取恰好填满分片，也要保留同时返回的非 EOF 错误。确认前的失败只尝试中止经过身份核对的临时会话，清理最多等待 5 秒，不删除正式路径。确认前持久化完整摘要。确认后核对原会话和目标路径，再对绑定版本的完整内容回读计算 SHA-256。确认响应丢失时仅按原会话查询，禁止再次确认。进程丢失后可用 `tbox-state` 核对已提交的流式记录，无法用 `-resume` 重建缺失的输入。

## 文件复制与目录回收

[文件复制协议](https://cloud.tencent.com/document/product/1339/71142)要求父目录已存在，默认冲突策略可能更名。后端先检查同一服务、库、空间、写入根、状态目录及编码，取得源读占用和目标写占用，核对源版本并准备父目录。新建使用 `ask`。显式允许覆盖时检查父目录中的真实拼写，使用 `overwrite`，不预删目标。服务端没有跨客户端条件替换保证。跨空间等不支持的组合可在提交前返回 `fs.ErrorCantCopy`。权限、占用、冲突和已提交后的失败均阻止自动转为本机传输。

复制成功需要精确路径回执以及一致的目标元数据。源提供 CRC64 时核对它，否则要求不透明的 ETag 相同。这里没有把 ETag 当作内容哈希。正常复制没有正文传输，测试另外打开源和目标独立比对。服务端更名、空回执、更换版本或查询失败都会返回错误，不创建未决记录。

[目录回收协议](https://cloud.tencent.com/document/product/1339/138754)依赖媒体库已开启回收站。**管理员确认保留策略并保证配置稳定后才可启用 `lab_purge`。** 操作前还要求当前空间的回收站列表中有仍在保留期内的记录。列表为空、无权限或格式异常时拒绝操作。预检和删除之间仍有配置变化的窗口，接口没有原子性的保留承诺。无法接受风险时保持默认关闭。

- 只允许处理持久化写入根的严格下级目录。空参数先解析为当前 Fs 根。账号根和写入根本身始终受保护。整棵子树持有独占写权限，未决操作或活动读写会阻止回收。
- 发送一次 `permanent=0` 和 `directory_only=0` 的请求。Purge 成功需要回收站 ID。单独的 204、404 或部分成功都不能证明已回收。运行时不再遍历回收站或以原路径消失判定本次操作成功。
- 允许普通删除时保留 `Purge` 保护入口。未显式开启递归操作时直接拒绝。返回 `ErrorCantPurge` 或省略该入口会触发上游的逐项删除回退。请勿通过 `--disable Purge` 移除此保护。
- 普通 `Rmdir` 保留完整判空和 `directory_only=1`。WebDAV DELETE 使用上游 VFS 的 `RemoveAll`，逐项记录文件和空目录的回收状态。覆盖已有目录时先确认操作权限、源目录有效且两棵树互不重叠，再复用同一回收逻辑。回收失败或结果不明即停止。

原生操作共用[异步任务](https://cloud.tencent.com/document/product/1339/71002)处理。任务 ID 仅留在当前调用中，轮询上限 30 秒。取消或等待中断后释放内存占用，不自动提交第二次。重启后请[刷新受影响的目录](operations.md#原生操作中断后如何确认)。旧版记录由 `tbox-state -reconcile` 兼容处理。

## 可重复验证

```sh
docker compose run --rm --no-deps -T go-tests sh -ec 'go mod download && go mod verify && go list -m github.com/rclone/rclone'
docker compose run --rm --no-deps -T go-tests go test -race -count=1 -timeout=12m ./...
docker compose run --rm --no-deps -T go-tests go vet ./...
```

默认测试不使用真实空间。GitHub 的 Integration tests 逐项要求 `FsCopy`、`FsPurge`、`FsPurgeRoot`、`ObjectAbout` 和 `ObjectMimeType` 通过，还运行 CLI、WebDAV 请求头、非空目录删除、流式上传与中断重传测试。Unit tests 包含协议拒绝、响应丢失、错误任务、异步轮询中断、输入错误、同大小内容损坏和配置边界。桌面挂载验收和真实云端写入留在单独的验证范围内。
