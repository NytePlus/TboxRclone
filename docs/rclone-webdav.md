# rclone 接入、必要测试子集与 WebDAV 契约

当前验收采用[单客户端并发约束](concurrency-contract.md)。受控进程内拒绝冲突操作，允许不同文件和同一上传的分片并行。只有上传新建持久记录。

## 1. 架构与实现边界

建议 `macOS Finder → rclone serve webdav → rclone VFS → 原生 sjtu backend → 交大 SMH API/对象存储`。另一条路径为 `macOS 应用 → rclone mount → VFS → 同一 backend`，需要单独验证本机挂载支持与权限。

不建议把当前 Tbox 放在原生 backend 下游：否则旧实现的重试、缓存、覆盖和取消问题依然保留。现有 C# 作为请求格式来源，不作为正确性 oracle。

固定参考 [rclone v1.76.1](https://github.com/rclone/rclone/tree/v1.76.1)，不要依赖会变化的 master。源码 go.mod 要求 Go 1.26.0。原始 Tbox 参考项目为 C#。以下是完整目标契约，不能因当前功能缺失而降低要求。

Compose 默认使用 5 秒目录元数据缓存（`TBOX_DIR_CACHE_TIME` 可覆盖；设为 `0s` 可关闭）。本客户端写入由 VFS 更新目录项；外部客户端的目录变更可能延迟至缓存过期后的查询才可见。内容缓存仍为 `off`，上传成功仍要求云端确认和独立内容核对。已有父目录每次直接查询完整路径，保留所有祖先的本地路径锁与未决日志检查，减少小文件写入的远程往返。 控制面只读 GET/HEAD 遇到传输失败时最多尝试 3 次（重试前分别等待 200/400 毫秒并响应取消）；HTTP 错误、协议错误和所有变更请求不自动重试。

## 2. 后端必要接口映射

来源：[fs/types.go](https://github.com/rclone/rclone/blob/v1.76.1/fs/types.go)、[fs/features.go](https://github.com/rclone/rclone/blob/v1.76.1/fs/features.go)。

| rclone 接口 | 云盘实现 | 必须满足 |
|---|---|---|
| NewFs、Name/Root/String、Precision/Hashes/Features | 配置、空间凭据 | 根是文件要正确返回 ErrorIsFile；能力声明真实 |
| List | 目录分页 | 返回完整一级目录，不能只返回第一页；目录不存在区别于空目录 |
| NewObject | directory?info | 文件/目录区分；ErrorObjectNotFound 与权限错误不混淆 |
| Put / Object.Update | 简单/分块+confirm | 0 字节、大文件、短流、覆盖、中断；最终路径必须符合请求 |
| Object.Open | 下载+Range | SeekOption/RangeOption、内容版本绑定、取消、关闭响应体 |
| Mkdir | directory PUT | 已有目录成功，已有文件冲突，父目录策略明确 |
| Rmdir | 目录只删空 | 不能映射递归删除；先 List 再 Delete 有 TOCTOU，优先验证 directory_only |
| Object.Remove | file DELETE | 错误分类、回收站语义；未知结果不误删重建对象 |
| Size/ModTime/Hash/Storable/Remote/Fs/String | 元数据 | 大数精确、ETag 不冒充 MD5、修改时间不可伪造 |
| SetModTime | 调查持久时间设置接口 | 无能力时返回对应不支持错误；Precision 使用 fs.ModTimeNotSupported，而不是只改内存后成功 |

可选能力包括 Move、DirMove、Copy、About、MimeType、受保护的 Purge 和 PutStream。各项开关和回退限制见[组件复用说明](rclone-reuse.md)。ChangeNotify、ListR、元数据/xattr 和公开的分片写接口仍后置。可选流式分片内部使用 rclone 的私有适配器，外部写入仍须经过路径与日志检查。

rclone v1.76.1 内置 hash 集合没有通用的 SMH CRC64 类型；先将 CRC64 留在上传内部校验，`Hashes()` 不虚报 MD5/SHA。跨端验收仍下载计算 SHA-256。若增加 rclone hash 类型，另行验证算法与上游约定。

所有 I/O 接受 ctx；有界生产者消费者队列、每文件分片并发上限、全局请求/内存上限同时生效。重试重建可读分片流，不能复用已经读完的 Reader。未知长度先 spool 或明确错误；Finder 目标要求最终支持缺少 Content-Length 的写入场景。

## 3. 必要测试子集

“单元测试”需要分三层：后端离线单元测试；rclone `fstests` 真实后端集成测试；WebDAV/VFS/macOS 系统测试。`fstests.Run` 不是纯单元测试，会真的创建和删除远端数据。

### 3.1 后端离线单元测试（持续补齐）

| 编号 | 必测内容 |
|---|---|
| U01 | URL 按段编码、JSON 转义、根路径、NFC/NFD/大小写策略 |
| U02 | size/CRC64 无精度损失；错误映射；业务失败/异步受理不返回成功 |
| U03 | token 到期/并发刷新/401/403，账户隔离，日志脱敏 |
| U04 | 分片 0、1、边界±1、50/51 授权批次；短 EOF/流读取错误；每次重放完整字节 |
| U05 | 超时发生在发送前/发送中/提交后；confirm/move/delete Unknown 状态及对账 |
| U06 | Range 200/206/416、远端忽略 Range、内容变化、ctx cancel 和响应体释放 |
| U07 | 持久日志恢复、缓存不足、错误校验和；既有文件不被失败上传破坏 |
| U08 | 分页游标重复/空页/末页、条目新增删除，避免死循环和误认完整 |
| U09 | 后端同路径变更保护、第二实例拒绝、未决操作恢复、abort 与 confirm 竞争；不要求 WebDAV 入口固定返回 423 |

用 Go `httptest`/可控 fake transport、故障点与可注入时钟；关键状态机用 `go test -race`。mock 可以验证客户端行为，不能证明真实服务器的原子性。

### 3.2 上游已有集成测试的最小关注集合

名称已经核对 [fstest/fstests/fstests.go](https://github.com/rclone/rclone/blob/v1.76.1/fstest/fstests/fstests.go)。多数是嵌套子测试，具有共享准备与清理；**初次验收运行整个 TestLiveIntegration**，不能用一长串平铺 regex 跳过父测试建立的数据。

| 必要能力 | 已有子测试名称 |
|---|---|
| 根/目录基础 | FsRmdirNotFound、FsRmdirEmpty、FsMkdir、FsMkdirRmdirSubdir、FsListEmpty、FsListDirEmpty、FsListDirNotFound、FsRmdirFull |
| 编码/对象不存在 | FsEncoding、FsNewObjectNotFound、FsNewObjectDir、FsIsFile、FsIsFileNotFound |
| 上传 | FsPutError、FsPutZeroLength、FsPutFiles、FsPutShortEOF、FsPutChunked、FsUploadUnknownSize |
| 完整列表 | FsListDirRoot、FsListSubdir、FsListLevel2、FsListFile1and2 |
| 内容读取 | ObjectSize、ObjectOpen、ObjectOpenSeek、ObjectOpenRange、ObjectPartialRead、ObjectOpenFingerprint |
| 更新/删除 | ObjectUpdate、ObjectRemove、ObjectModTime、ObjectSetModTime、ObjectHashes |
| 服务端操作（启用对应能力时必测） | FsCopy、FsMove、FsDirMove、FsPurge、FsPurgeRoot、ObjectAbout、ObjectMimeType、FsPutStream |

未注册能力而 SKIP，不算该能力通过。未知长度允许按后端合同返回错误的测试，也不等于 Finder 未知长度写入需求已满足。分片大小配置需要接入 fstests 的相关选项，单纯内部实现 multipart 不保证 chunk 测试实际覆盖边界。

后端集成测试采用下述完整接线；实际入口见 `backend/sjtu/test/integration_test.go`，必须配置隔离空间后显式运行：

```go
func TestLiveIntegration(t *testing.T) {
    fstests.Run(t, &fstests.Opt{
        RemoteName: "TestSjtu:",
        NilObject:  (*sjtu.Object)(nil),
    })
}
```

配置 `TestSjtu:` 的根只指向专用实验目录。当前 Compose 提供 `go-tests`（固定 Go 工具链）、`webdav`、`fault-proxy` 等服务；源码、配置只读挂载，缓存与日志单独持久卷，secrets 不写入镜像或 git。在项目根目录执行：

```sh
go test -race ./...
go test ./backend/sjtu/test -run '^TestLiveIntegration$' -count=1 -v
go test -count=1 github.com/rclone/rclone/cmd/serve/webdav github.com/rclone/rclone/vfs/...
```

第一条会运行 backend/sjtu、SMH、日志、恢复和故障代理等离线测试；未配置真实空间时 TestLiveIntegration 明确跳过。日常精简回归须保留父层，例如上游短 EOF 的路径是 `TestLiveIntegration/FsMkdir/FsPutShortEOF`；运行记录应核对实际 RUN/PASS/SKIP 数，不能以“没有跑任何测试的 exit 0”过关。

### 3.3 已有 WebDAV 回归

[WebDAV 实现与回归测试](https://github.com/NytePlus/rclone/tree/ceca990657c5a41edf078aa5dd544633f04dd459/cmd/serve/webdav)在同一模块维护。上面的第三条命令会同时加载上游测试和项目新增的 WebDAV、VFS 测试。移动行为另由 `fs/operations` 回归覆盖。

[rclone WebDAV tests](https://github.com/rclone/rclone/blob/v1.76.1/cmd/serve/webdav/webdav_test.go) 包含 TestWebDav、TestHTTPFunction、TestCompressedTextFile、TestCompressedPROPFIND、TestRangeRequestNotCompressed、TestMoveDefaultsToOverwrite、TestMoveOverwriteFalseStillRejects。整包运行优先，后两项尤其对应 Finder 覆盖行为。默认本地测试后端通过不代表交大端到端通过，要将协议场景在 sjtu 后端上再执行。

## 4. Finder 所需 WebDAV 需求子集

规范依据：[RFC 4918](https://www.rfc-editor.org/rfc/rfc4918)、[HTTP Semantics RFC 9110](https://www.rfc-editor.org/rfc/rfc9110)。下表是目标产品验收要求，不是已证明的 Finder 所有版本请求清单。

| 方法/能力 | 最小正确语义 |
|---|---|
| OPTIONS | 只声明真实支持的 DAV class 与 Allow；Class 2 必须有实际锁约束 |
| PROPFIND | Depth 0/1，allprop/propname/显式属性；207 内各属性状态；collection、size、mtime、ETag，href 正确编码；无限深度可按规范拒绝，不静默当成 1 |
| GET/HEAD | 完整内容；HEAD 无 body；Range 单段/后缀/越界正确；If-None-Match/If-Match/If-Range；读取期间禁止外部替换 |
| PUT | 新建 201、覆盖 200 或 204；完整长度验证、空文件、未知长度、失败不破坏旧版本；不依赖 PUT 条件头 |
| MKCOL | 新建 201；已有目录可返回 201 |
| DELETE | 完成后 204。VFS 递归删除文件和空目录，每项独立记账。遇错停止，异步任务未完成不能返回成功 |
| MOVE | Destination 校验，Overwrite 缺省 T，F 时已有目标 412；创建 201/覆盖 204；父目录/后代环路/文件与目录冲突；源与目标均检查条件/锁 |
| COPY | 文件与目录、Depth、Overwrite、部分失败明确；不能只创建空目录却声称复制完成 |
| LOCK/UNLOCK | rclone 进程内 exclusive write 最小支持、刷新、Timeout、未存在资源锁定、Depth 锁、If token 和标准冲突响应；发现信息真实；重启后客户端重新取得锁 |
| PROPPATCH | 支持的属性真正持久化；不支持按属性报告失败；单请求失败遵循原子处理和 failed dependency，不能 DTO 修改即报成功 |

额外验收：`.DS_Store`、`._` AppleDouble 文件、隐藏文件、扩展名、拖拽目录、快速查看、应用“临时文件+重命名”安全保存。不能声称完整 POSIX ACL、xattr、hardlink 或 symlink 兼容；支持范围由对应实测决定，不静默丢失元数据。

SJTU 的 WebDAV 目录覆盖会逐项删除目标目录。删除和后续复制或移动各自可能失败，操作前请确认[删除与覆盖权限](operations.md#webdav-删除与覆盖)。`TestWebDAVDirectoryDelete`、`TestWebDAVDirectoryOverwrite` 和 `TestWebDAVFileOverwriteWithoutPurge` 通过回环 WebDAV 服务及本地 SMH 模拟器验证这些行为。

## 5. rclone 不自动提供的保证

[Journal 范围](product-boundaries.md#journal-的范围)由后端调用决定。原生 `Fs.Copy` 不写 Journal。WebDAV COPY 如果把源内容写入目标 `Put`，目标仍是一次上传。文件和空目录删除保留任务 ID 和回执，不备份内容。原生移动与 Purge 仅在内存中跟踪。网络中断后要刷新受影响的目录，勿用本地缓存推断请求结果。

`serve webdav` 源码创建 `webdav.NewMemLS()`。这是单服务进程锁；服务重启、多实例、直接网页修改都会突破其保护边界。发生重启后客户端必须能重取锁；如果产品要求锁跨重启持久化，需要单独实现并测试，不能只改 backend。

[VFS 文档](https://github.com/rclone/rclone/blob/v1.76.1/vfs/vfs.md) 说明缓存模式下关闭文件并达到 write-back 延迟后才上传，重启时同配置可重试缓存中的未上传数据；这不等价于掉电时任意已应答字节都已 fsync 到磁盘。`--vfs-write-back 0s` 也不能自行证明 HTTP 成功与远端提交严格同步。

产品必须展示/记录：本地待同步、正在上传、云端已确认、冲突、失败。对“云端已确认”只能在确认及必要内容验证完成后给出信号。需要严格同步 PUT 成功语义时，审计并可能修改 WebDAV/VFS 响应边界；仅设置缓存选项不够。

## 6. 效率指标与发布门槛

初始实验矩阵：1 KiB/4 MiB/256 MiB/2 GiB 文件；1/4/8 文件并发；1/2/4/8 分片并发；4/16/32 MiB 分片（先验证服务端允许）；目录 0/1/50/51/1000 项。记录直连原始 API、rclone copy、WebDAV、Finder 四条路径。

Compose 默认单文件上限 `TBOX_MAX_UPLOAD=8G`、总 spool 预算 `TBOX_MAX_SPOOL=16G`。WebDAVFS 的分块 PUT 可携带预期文件大小，只有未提供任何长度时才需要按单文件上限预留逻辑预算；超过上限会中止输入，不能将 Finder 的等待或 -36 错误当作吞吐结果。提高单文件上限时也需评估总预算与并发数。

指标：端到端吞吐、首字节、p50/p95 元数据延迟、API 次数、重试字节、RSS、CPU、缓存占用、恢复时间、残留 session 数。建议初始大文件吞吐目标为同条件直连 API 的 ≥80%，属于待测工程目标，不是当前性能结论。元数据操作与大文件传输应独立限流，防止 Finder 列目录被大上传挤死。

通过门槛：完整内容 SHA-256 一致；P0 场景无数据丢失/静默损坏/错误成功；Unknown 均可收敛或明确保留冲突；缓存容量不足不误报成功；源不会在目标达到约定持久边界前被适配器删除；所有 skip 与未验证能力显式列出；最后在真实 macOS/Finder 版本上验收。Linux Docker 测试不能替代 macOS webdavfs 与进程信号行为。

2026-11-14验收边界更新：用户明确不要求 AppleDouble 元数据保留，因此完整 xattr/resource fork 往返不作为上线阻断项。现有支持保留；Finder 复制 opaque resource fork 时存在丢失，历史失败证据保留在 `evidence/ST-014-F/`。该决定不豁免文件主体内容和文件名完整性。
