# rclone 后端与 WebDAV 回归

## 测试放在哪里

| 位置 | 测试范围 |
|---|---|
| [SJTU 后端](../../backend/sjtu) | 单元测试与业务文件放在一起，验证配置、路径编码、写入边界、版本检查、上传策略、并发控制、会话释放、容量和错误映射。 |
| [内部子包](../../internal/sjtu) | 各子包就近测试 HTTP 协议、日志持久化、分片传输和空间所有权等能力。 |
| [集成测试](../../backend/sjtu/integration) | 通过公开接口验证上传、移动、删除、故障恢复、rclone 文件系统契约和 WebDAV 请求。 |

## 运行离线测试

常规集成测试通过本机回环地址访问模拟云盘。`TestBackendContract` 调用上游 `fstests.Run`，会创建、修改和删除模拟对象。不要给常规门禁配置真实远端。

```sh
# 检查后端及其内部子包
docker compose run --rm go-tests go test -race -count=1 ./backend/sjtu ./internal/sjtu/...
# 运行全部离线集成测试
docker compose run --rm go-tests go test -race -count=1 -skip '^TestLive' ./backend/sjtu/integration
# 仅运行 rclone 文件系统契约测试
docker compose run --rm go-tests go test -race -count=1 ./backend/sjtu/integration -run '^TestBackendContract$' -v
# 全仓库离线测试和静态分析
docker compose run --rm go-tests setpriv --bounding-set=-dac_override,-dac_read_search go test -race -count=1 -timeout=12m -skip '^TestLive' ./...
docker compose run --rm go-tests go vet ./...
```

容器以 root 运行时去掉绕过权限检查的能力，才能验证不可读文件等失败行为。

默认测试不使用真实空间。GitHub 的集成测试逐项要求 `FsCopy`、`FsPurge`、`FsPurgeRoot`、`ObjectAbout` 和 `ObjectMimeType` 通过，还运行命令行、WebDAV 请求头、非空目录删除、流式上传与中断重传测试。跨模块的故障注入测试随集成测试运行。真实云盘用例统一以 `TestLive` 开头，常规门禁跳过这些用例。桌面挂载验收和真实云端写入留在单独的验证范围内。

## 离线单元测试

| 编号 | 必测内容 |
|---|---|
| U01 | URL 按段编码、JSON 转义、根路径、NFC/NFD/大小写策略 |
| U02 | size/CRC64 无精度损失；错误映射；业务失败/异步受理不返回成功 |
| U03 | 令牌到期/并发刷新/401/403，账户隔离，日志脱敏 |
| U04 | 分片 0、1、边界±1、50/51 授权批次；短 EOF/流读取错误；每次重放完整字节 |
| U05 | 超时发生在发送前/发送中/提交后；确认提交和逐项删除结果未知时只读核对，移动报错后刷新源和目标 |
| U06 | Range 200/206/416、远端忽略 Range、内容变化、上下文取消和响应体释放 |
| U07 | 持久日志恢复、缓存不足、错误校验和；既有文件不被失败上传破坏 |
| U08 | 分页游标重复/空页/末页、条目新增删除，避免死循环和误认完整 |
| U09 | 后端同路径变更保护、第二实例拒绝、未决操作恢复、中止上传与确认提交竞争；不要求 WebDAV 入口固定返回 423 |

用 Go `httptest`/可控模拟传输层、故障点与可注入时钟；关键状态机用 `go test -race`。模拟测试可以验证客户端行为，不能证明真实服务器的原子性。

本地回归可用下列命令单独运行，不需要云盘凭据。`TestWebDAVNativeResponseLoss` 在本地 SMH 执行操作后丢弃响应，检查 WebDAV 报错且没有重发。`TestNativeTaskProcessDeath` 在轮询异步删除时终止子进程，用原状态目录重启，检查同名新文件受到保护、只按已持久化的任务 ID 获取原任务结果。`TestWebDAVDirectoryDelete` 和 `TestWebDAVDirectoryDeleteRetry` 验证逐项回收、部分失败和手动重试。`TestLegacyNativeRecovery` 验证旧记录只通过 GET 核对云端。这些测试不能证明真实云端的原子性。

```sh
docker compose run --rm go-tests go test -race -count=1 ./backend/sjtu/integration \
  -run '^Test(Native|WebDAVNative|WebDAVDirectoryDelete|LegacyNative)'
```

## 上游文件系统契约

[fstests](https://github.com/NytePlus/rclone/blob/ceca990657c5a41edf078aa5dd544633f04dd459/fstest/fstests/fstests.go) 的子测试共用父测试准备的数据和清理流程。运行完整的 `TestBackendContract`，核对实际 RUN、PASS、SKIP。

| 必要能力 | 已有子测试名称 |
|---|---|
| 根/目录基础 | FsRmdirNotFound、FsRmdirEmpty、FsMkdir、FsMkdirRmdirSubdir、FsListEmpty、FsListDirEmpty、FsListDirNotFound、FsRmdirFull |
| 编码/对象不存在 | FsEncoding、FsNewObjectNotFound、FsNewObjectDir、FsIsFile、FsIsFileNotFound |
| 上传 | FsPutError、FsPutZeroLength、FsPutFiles、FsPutShortEOF、FsPutChunked、FsUploadUnknownSize |
| 完整列表 | FsListDirRoot、FsListSubdir、FsListLevel2、FsListFile1and2 |
| 内容读取 | ObjectSize、ObjectOpen、ObjectOpenSeek、ObjectOpenRange、ObjectPartialRead、ObjectOpenFingerprint |
| 更新/删除 | ObjectUpdate、ObjectRemove、ObjectModTime、ObjectSetModTime、ObjectHashes |
| 服务端操作（启用对应能力时必测） | FsCopy、FsMove、FsDirMove、FsPurge、FsPurgeRoot、ObjectAbout、ObjectMimeType、FsPutStream |

未注册能力而 SKIP，不算该能力通过。未知长度允许按后端合同返回错误的测试，也不等于 Finder 未知长度写入需求已满足。分片大小配置需要接入 fstests 的相关选项，单纯内部实现分片上传不保证分片测试实际覆盖边界。

真实空间的 `TestLiveIntegration` 仅供独立补充实验。它要求显式指定 `TBOX_LIVE_REMOTE` 为隔离的 `sjtu:codex-api-lab/<run-id>`，未配置时跳过。模拟器无法证明真实服务端原子性或 Finder 行为。

## WebDAV 回归

[定制 rclone 的独立测试](../design/rclone-fork.md#如何单独验证)覆盖 HTTP 处理器与 VFS。本项目用回环 WebDAV 和模拟 SMH 检查后端组合行为。`TestWebDAVCrossTypeOverwrite` 检查文件与目录互相替换后返回 204，并验证源和目标。跨后端回归入口为 `scripts/ci/remote_edges.py` 和 `scripts/ci/webdav_remotes.py`。

### Finder 所需 WebDAV 需求子集

规范依据：[RFC 4918](https://www.rfc-editor.org/rfc/rfc4918)、[HTTP 语义规范 RFC 9110](https://www.rfc-editor.org/rfc/rfc9110)。下表是目标产品验收要求，不是已证明的 Finder 所有版本请求清单。

| 方法/能力 | 最小正确语义 |
|---|---|
| OPTIONS | 只声明真实支持的 DAV 能力等级与 Allow；第 2 级必须有实际锁约束 |
| PROPFIND | Depth 0/1，allprop/propname/显式属性；207 内各属性状态；collection、size、mtime、ETag，href 正确编码；无限深度可按规范拒绝，不静默当成 1 |
| GET/HEAD | 完整内容；HEAD 不返回正文；Range 单段/后缀/越界正确；If-None-Match/If-Match/If-Range；读取期间禁止外部替换 |
| PUT | 新建 201、覆盖 200 或 204；完整长度验证、空文件、未知长度、直接上传在提交前失败不破坏旧版本；不依赖 PUT 条件头 |
| MKCOL | 新建 201；已有目录可返回 201 |
| DELETE | 完成后 204。VFS 递归删除文件和空目录，每项独立记账。遇错停止，异步任务未完成不能返回成功 |
| MOVE | Destination 校验，Overwrite 缺省 T，F 时已有目标 412；创建 201/覆盖 204；拒绝路径重叠，允许文件与目录相互覆盖；源与目标均检查条件/锁 |
| COPY | 文件与目录、Depth、Overwrite、部分失败明确；不能只创建空目录却声称复制完成 |
| LOCK/UNLOCK | rclone 进程内独占写锁最小支持、刷新、Timeout、未存在资源锁定、Depth 锁、`If` 请求头中的锁令牌和标准冲突响应；发现信息真实；重启后客户端重新取得锁 |
| PROPPATCH | 支持的属性真正持久化；不支持按属性报告失败；单请求失败遵循原子处理和依赖失败，不能只修改内存中的数据结构就报告成功 |

SJTU 的 WebDAV 目录覆盖会逐项删除目标目录。删除和后续复制或移动各自可能失败，操作前请确认[删除与覆盖权限](../user/operations.md#webdav-删除与覆盖)。`TestWebDAVDirectoryDelete`、`TestWebDAVDirectoryOverwrite` 和 `TestWebDAVFileOverwriteWithoutPurge` 通过回环 WebDAV 服务及本地 SMH 模拟器验证这些行为。

扩展属性与资源分叉不在系统保证范围内。真实 Finder 操作及其证据要求见[系统验收](verification.md)。
