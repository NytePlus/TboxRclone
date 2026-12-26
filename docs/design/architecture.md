# SJTU 后端与 rclone 的分工

`cmd/tboxrclone` 在完整的 rclone 命令和后端集合中注册 SJTU。可直接执行命令，也可启动 WebDAV 服务。Finder 直接连接该服务，生产路径不经过额外代理。

```text
Finder → macOS webdavfs → rclone serve webdav → VFS ─┐
                                                    ├→ backend/sjtu → smh → 交大云盘
                       tboxrclone 命令行 → operations ─┘
```

## 代码分工

| 组件 | 职责 |
|---|---|
| rclone | 处理命令行、WebDAV 和 VFS 请求，调用文件系统接口 |
| [SJTU 后端](../../backend/sjtu) | `Fs` 和 `Object` 直接实现文件操作，转换路径和配置，检查权限与版本，选择传输方式，返回 rclone 对象、错误和重试标记 |
| [SMH 客户端](../../internal/sjtu/smh) | 构造 HTTP 请求，处理令牌、签名、分页和异步任务，校验响应格式、范围及 ETag |

`internal/sjtu/` 只包含独立子包。后端按需调用 [journal](../../internal/sjtu/journal) 保存操作状态、[transfer](../../internal/sjtu/transfer) 传输文件、[recovery](../../internal/sjtu/recovery) 核对云端结果。[ownership](../../internal/sjtu/ownership) 管理进程对云空间和状态目录的占用，[cloudpath](../../internal/sjtu/cloudpath) 提供路径校验与比较，[defaults](../../internal/sjtu/defaults) 集中定义默认值和限制。[treebackup](../../internal/sjtu/treebackup) 用于旧日志和独立验收。

## 从文件操作找到实现

- **读取**由 [List 和 NewObject](../../backend/sjtu/read.go) 查询元数据。[Object.Open](../../backend/sjtu/object.go) 解析范围，读取期间保留路径占用，关闭时释放。
- **创建目录**由 [Fs.Mkdir](../../backend/sjtu/mkdir.go) 将相对路径转换成完整云盘路径。上传、复制和移动准备父目录时直接使用已编码的路径，避免重复拼接远端根目录。
- **上传**由 [Object.Update](../../backend/sjtu/object.go) 解析长度提示，[上传逻辑](../../backend/sjtu/upload.go) 在读取正文前检查写入范围、取得路径占用和并发额度，再选择[流式上传](../../backend/sjtu/stream.go)或持久化上传。
- **复制和移动**由 [Fs.Copy](../../backend/sjtu/copy.go)、[Fs.Move 和 Fs.DirMove](../../backend/sjtu/move.go) 处理。后端同时占用源和目标路径，按操作类别[核对版本](../../backend/sjtu/version.go)，再调用 SMH 原生接口。后端通过 rclone 错误类型控制失败后的回退。
- **删除**由 [Object.Remove 和 Fs.Rmdir](../../backend/sjtu/delete.go) 逐项保存删除意图和回执。原生 `Fs.Purge` 适用独立的递归回收策略。详见[操作日志的范围](product-boundaries.md#操作日志的范围)。

同一进程内，指向同一云空间的不同远端配置共享[路径占用和并发额度](../../backend/sjtu/access.go)。[写操作会话](../../backend/sjtu/mutation.go) 管理日志句柄和额度释放，[写入边界](../../backend/sjtu/write_root.go) 限制可修改的目录范围。

## 后端必要接口映射

来源：[fs/types.go](https://github.com/NytePlus/rclone/blob/ceca990657c5a41edf078aa5dd544633f04dd459/fs/types.go)、[fs/features.go](https://github.com/NytePlus/rclone/blob/ceca990657c5a41edf078aa5dd544633f04dd459/fs/features.go)。

| rclone 接口 | 云盘实现 | 必须满足 |
|---|---|---|
| NewFs、Name/Root/String、Precision/Hashes/Features | 配置、空间凭据 | 根是文件要正确返回 ErrorIsFile；能力声明真实 |
| List | 目录分页 | 返回完整一级目录，不能只返回第一页；目录不存在区别于空目录 |
| NewObject | directory?info | 文件/目录区分；ErrorObjectNotFound 与权限错误不混淆 |
| Put / Object.Update | 简单/分块+确认提交 | 0 字节、大文件、短流、覆盖、中断；最终路径必须符合请求 |
| Object.Open | 下载+Range | SeekOption/RangeOption、内容版本绑定、取消、关闭响应体 |
| Mkdir | directory PUT | 已有目录成功，已有文件冲突，父目录策略明确 |
| Rmdir | 只删空目录 | 不能映射递归删除；先判空，再使用 directory_only=1 |
| Object.Remove | file DELETE | 错误分类、回收站语义；未知结果不误删重建对象 |
| Size/ModTime/Hash/Storable/Remote/Fs/String | 元数据 | 大数精确、ETag 不冒充 MD5、修改时间不可伪造 |
| SetModTime | 调查持久时间设置接口 | 无能力时返回对应不支持错误；Precision 使用 fs.ModTimeNotSupported，而不是只改内存后成功 |

当前固定的 rclone 内置哈希集合没有通用的 SMH CRC64 类型；先将 CRC64 留在上传内部校验，`Hashes()` 不虚报 MD5/SHA。跨端验收仍下载计算 SHA-256。若增加 rclone 哈希类型，另行验证算法与上游约定。

## 功能与入口

| 功能 | 如何使用 | 限制 |
|---|---|---|
| 空间用量 | `tboxrclone about sjtu:` 或添加 `--json` | 使用当前空间的计数。缺失值和无限配额没有可报告的字节上限。真实的 0 会保留 |
| MIME | `Object.MimeType`、WebDAV PROPFIND | 只读元数据。无有效提示时使用 rclone 的文件名规则 |
| 同空间文件复制 | 同一配置的 `copy`、`copyto` 可调用 `Fs.Copy` | 需要 `lab_writes`，替换还需要 `lab_overwrite`。WebDAV COPY 仍使用原有流式路径 |
| 整目录移到回收站 | 命令行 `purge` 使用 `Fs.Purge`，WebDAV 目录覆盖由 VFS 逐项删除 | 原生整目录回收需要 `lab_writes`、`lab_delete`、`lab_purge` 全部开启。WebDAV 预删除不检查 `lab_purge`。完整命令行提供上游的 `purge` 命令，SJTU 仍受后端回收保护约束 |

容量来自 [SMH 空间用量接口](https://intl.cloud.tencent.com/zh/document/product/1283/75424)。只接受与配置精确匹配的单一空间。解码后保留字节整数，`null` 容量与字段缺失在 SMH 层分开表示。不给未知的空闲量补零，也不通过总量减去已用量推算。认证失败和网络错误直接报告。

文件类型取自列表与详情中的 `contentType`。Go 的 MIME 解析器会检查并规范化类型及参数。空值、通配符、换行、无效类型和通用二进制提示会回退到 `fs.MimeTypeFromName`。列表不会额外逐个查询文件。更新成功后使用新元数据。GET 和 HEAD 由上游根据扩展名或内容推断类型。

## 复用决策

| 关注点 | 采用的实现 | SJTU 仍负责的检查 |
|---|---|---|
| HTTP 控制请求 | [rclone lib/rest](https://github.com/NytePlus/rclone/blob/ceca990657c5a41edf078aa5dd544633f04dd459/lib/rest/rest.go) 的请求构造和发送 | 按段转义、个人空间凭据、禁用重定向和请求体重放、限制响应大小、清洗错误、解析业务状态和数组 |
| 节流与重试 | [lib/pacer](https://github.com/NytePlus/rclone/blob/ceca990657c5a41edf078aa5dd544633f04dd459/lib/pacer/pacer.go) 的 `CallNoRetry` | 同一 SMH 客户端内的控制请求共享节奏。429 与 503 触发退避。仅 GET、HEAD 的瞬时传输错误使用既有只读重试预算，数据分片续签和恢复另行判断 |
| 文件名和范围 | `encoder.MultiEncoder`、`RangeOption.Decode` 和 `SeekOption` | 保留原始编码和路径边界。路径占用按 Unicode 折叠及 NFC 取比较键。响应必须符合请求的版本、206、Content-Range 和字节数 |
| 认证和数据面 | 复用现有 SMH 个人空间令牌刷新和签名传输 | 控制面令牌与数据面请求隔离。授权失败使原令牌失效，写请求只发送一次。日志不保存临时签名、授权头或完整请求 URL |
| 分片 | 可选流式路径复用 [lib/multipart.UploadMultipart](https://github.com/NytePlus/rclone/blob/ceca990657c5a41edf078aa5dd544633f04dd459/lib/multipart/multipart.go) 的读取、缓冲池及并发控制 | 由私有适配器处理 SJTU 一基分片号、批量签名与续签。后端未向外开放绕过路径占用和持久化意图的 `OpenChunkWriter` |
| 原生移动和改名 | 后端提交一次 SMH 文件或目录移动 | 核对路径、源类型、覆盖策略和任务结果，不下载源、不做 tar。`treebackup` 只用于旧版日志和独立验收 |

依赖通过 [go.mod](../../go.mod) 固定，WebDAV 改动和上游合并请求见 [rclone 定制分支](rclone-fork.md)。上传策略见[三种上传模式](reliability.md#三种上传模式)。

## 文件复制与目录回收

[文件复制协议](https://cloud.tencent.com/document/product/1339/71142)要求父目录已存在，默认冲突策略可能更名。后端先检查同一服务、库、空间、写入根、状态目录及编码，取得源读占用和目标写占用，核对源版本并准备父目录。新建使用 `ask`。显式允许覆盖时检查父目录中的真实拼写，使用 `overwrite`，不预删目标。服务端没有跨客户端条件替换保证。跨空间等不支持的组合可在提交前返回 `fs.ErrorCantCopy`。权限、占用、冲突和已提交后的失败均阻止自动转为本机传输。

复制成功需要精确路径回执以及一致的目标元数据。源提供 CRC64 时核对它，否则要求不透明的 ETag 相同。这里没有把 ETag 当作内容哈希。正常复制没有正文传输，测试另外打开源和目标独立比对。服务端更名、空回执、更换版本或查询失败都会返回错误，不创建未决记录。

[目录回收协议](https://cloud.tencent.com/document/product/1339/138754)依赖媒体库已开启回收站。**管理员确认保留策略并保证配置稳定后才可启用 `lab_purge`。** 操作前还要求当前空间的回收站列表中有仍在保留期内的记录。列表为空、无权限或格式异常时拒绝操作。预检和删除之间仍有配置变化的窗口，接口没有原子性的保留承诺。无法接受风险时保持默认关闭。

- 只允许处理持久化写入根的严格下级目录。空参数先解析为当前 Fs 根。账号根和写入根本身始终受保护。整棵子树持有独占写权限，未决操作或活动读写会阻止回收。
- 发送一次 `permanent=0` 和 `directory_only=0` 的请求。Purge 成功需要回收站 ID。单独的 204、404 或部分成功都不能证明已回收。运行时不再遍历回收站或以原路径消失判定本次操作成功。
- 允许普通删除时保留 `Purge` 保护入口。未显式开启递归操作时直接拒绝。返回 `ErrorCantPurge` 或省略该入口会触发上游的逐项删除回退。请勿通过 `--disable Purge` 移除此保护。

普通 `Rmdir` 判空并使用 `directory_only=1`。WebDAV 逐项删除与命令行整目录回收的区别见[删除与覆盖权限](../user/operations.md#webdav-删除与覆盖)。
