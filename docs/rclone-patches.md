# rclone WebDAV 改动与上游贡献

六项改动在 v1.76.1 上复现并拆分，提交上游时以 [8c74101](https://github.com/rclone/rclone/commit/8c7410122f23cd2f6e4681e5b5a3891a264b9b0a) 为基线。另有 [#10740](https://github.com/rclone/rclone/pull/10740) 独立处理 Rcat 探测阶段的异常 EOF。

TboxRclone 的 [go.mod](../go.mod) 固定在 [NytePlus/rclone 综合提交](https://github.com/NytePlus/rclone/commit/ceca990657c5a41edf078aa5dd544633f04dd459)。下列分支分别用于评审，单个分支只包含部分功能。它们修改了部分相同的函数，合并时需要协调请求状态、错误映射和关闭顺序。

| 类别 | 功能 |
|---|---|
| 通用 Bug | PUT/COPY 输入完整性保护 |
| 通用 Bug | HTTP 状态码处理 |
| 通用 Bug | COPY/MOVE 源目标路径重叠检查 |
| 通用扩展 | 上传文件大小传递 |
| 通用扩展 | 上传取消通知 |
| 通用扩展 | PROPFIND 请求内复用目录结果 |

## 1. PUT/COPY 输入完整性保护

**分支** `fix/webdav-copy-read-errors` · [PR #9936](https://github.com/rclone/rclone/pull/9936)

当 PUT 声明 8 字节却只写入 4 字节，或 COPY 读取源文件到一半报错时，WebDAV 仍会关闭目标句柄。正常关闭可能把已收到的前缀当成完整文件提交。原版处理器在短流和长流测试中都返回了 201。

分支对 PUT 请求体和 COPY 源文件共用一套检查。它记录预期长度、已读字节数、是否读到正常 EOF 和读取错误。已知长度必须相符，未知长度也必须正常读完。输入失败时，支持 `CloseWithError` 的目标句柄会收到中止原因。

**边界**　只能检查 HTTP 层实际交给处理器的字节。未知长度且正常 EOF 时无法发现缺失的尾部。COPY 仍可能预删除旧目标，检查不会恢复它。

**回归**　`TestPutRejectsIncompleteBody`、`TestPutAcceptsCompleteBody` 和 `TestCopySourceFailureRejectsPartialFile` 覆盖短流、超长、读取错误、空文件和完整输入，并检查目标实际内容。

## 2. HTTP 状态码处理

**分支** `codex/webdav-http-status` · [PR #10753](https://github.com/rclone/rclone/pull/10753)

PUT、GET 和 HEAD 共用 HTTP 状态码映射。要让客户端看到正确的失败原因，写入时需要保留后端错误，读取时需要选对发送响应头的时机。

### PUT 写入与关闭失败

后端因配额不足提前停止接收时，VFS 写入端可能只收到管道已关闭。即使关闭句柄保留了真实错误，WebDAV 也可能统一返回 405，客户端就无法区分容量不足、名称冲突和方法不支持。

分支由 VFS 上传任务用原始错误关闭管道。WebDAV 仅延迟发送 PUT 的通用 405，取得错误后将 `os.ErrExist` 映射为 409，并采用后端通过 `HTTPStatus()` 明确给出的 4xx 或 5xx。未知错误仍返回 405，响应不输出内部错误详情。

**回归**　`TestPutMapsBackendExistsToConflict` 和 `TestStreamingPutPreservesEarlyRejection` 分别检查关闭失败和写入途中拒绝，覆盖 409、507、被包装的错误以及无效状态码。

### GET 和 HEAD 读取失败

原版可能把权限不足和元数据服务故障都报告为 404。VFS 还可能在首次读取时才打开远端文件，此时普通 GET 已发出 200，Range GET 已发出 206。

分支保留真正的 404，权限不足返回 403，其他元数据故障采用有效后端状态或 500。GET 等到首次写出正文再发送成功响应头，首次读取失败且未写出数据时返回 502。HEAD、空文件和无效 Range 不需要为此打开文件内容。

**边界**　客户端已收到正文后，服务端不能改写之前的 HTTP 状态码。这项修复不提供下载续传。

**回归**　`TestReadMetadataErrorStatus`、`TestReadOpenFailureDoesNotSendSuccess` 和 `TestDeferredReadHeadersPreserveBodylessResponses` 检查错误状态、Range、重试读取和无正文响应。

## 3. COPY/MOVE 源目标路径重叠检查

**分支** `codex/webdav-path-overlap` · [PR #10751](https://github.com/rclone/rclone/pull/10751)

把 `/A/B` 覆盖到 `/A` 时，预删除目标会连源目录一起删除。反过来把 `/A` 复制进 `/A/B` 可能让递归复制再次遇到自己的输出。同路径复制也可能因 BaseURL 处理差异绕过原有检查。

分支在调用 WebDAV 处理器之前去掉目标的 BaseURL，清理路径并执行 Unicode NFC 规范化。VFS 或后端大小写不敏感时还会统一大小写。路径相同、互为祖先或涉及根路径时返回 403。比较按路径段进行，`/a` 与 `/ab` 不冲突。普通异路径覆盖沿用原版行为。

**回归**　`TestRejectOverlappingPaths` 检查带前缀和无前缀的 COPY/MOVE、源内容是否保留，以及相似名称的正常复制。相关讨论见 [Issue #10366](https://github.com/rclone/rclone/issues/10366) 和 [PR #10369](https://github.com/rclone/rclone/pull/10369)。目录移入自身的 VFS 问题见 [#10367](https://github.com/rclone/rclone/issues/10367) 和 [#10372](https://github.com/rclone/rclone/pull/10372)。

## 4. 上传文件大小传递

**分支** `codex/webdav-upload-size` · [PR #10754](https://github.com/rclone/rclone/pull/10754)

WebDAV 可以从 `Content-Length` 取得上传大小。Finder 分块写入时还可能用 `X-Expected-Entity-Length` 表示整个文件的大小。VFS 转成流式上传后，后端看到的源大小仍可能是 -1，难以提前规划分片。

分支在读取正文前解析长度，拒绝重复、非法或相互冲突的声明并返回 400。已知大小通过 VFS 的 `SetUploadSizeHint` 传给实现 `WithUploadSizeHint` 的后端。未知大小和未实现该接口的后端保持原有流式行为。

**边界**　长度提示只说明客户端打算发送多少字节。综合版还将该值交给第 1 项检查，用于识别 Finder 提前中断却正常结束分块请求的情况。单独的大小传递分支不判定上传是否完整。

**回归**　`TestPutLengthFraming`、`TestStreamingPutSizeHint`、`TestInvalidUploadLength` 和 `TestLargeUploadSizeHint` 检查标准长度、分块提示、无提示、重复、冲突和数字溢出，并确认后端实际收到的大小。

## 5. 上传取消通知

**分支** `codex/webdav-upload-cancel` · [PR #10755](https://github.com/rclone/rclone/pull/10755)

客户端取消 PUT 时，后端可能还在等待输入，也可能已经读完请求体、正在提交。VFS 的上传上下文可以比 HTTP 请求存活得更久，仅检查 EOF 无法中断这两种等待。

分支使用 `context.AfterFunc` 监听 PUT 请求取消，调用流式写句柄已有的 `CloseWithError`。正常关闭完成后解除监听。如果取消先关闭句柄，后续关闭应保留取消原因，避免重复关闭错误掩盖它。

**边界**　后端必须响应取消信号。取消不会撤销已成功的云端提交，丢失提交响应时仍需核对远端结果。

**回归**　`TestStreamingPutCancellation` 分别在写入阻塞和正文读完后取消，检查后端收到 `context.Canceled`、请求结束、目标没有残缺文件。

## 6. PROPFIND 请求内复用目录结果

**分支** `codex/webdav-propfind-listing` · [PR #10752](https://github.com/rclone/rclone/pull/10752)

Finder 浏览目录时会用 PROPFIND 查询子项属性。关闭 VFS 目录缓存后，WebDAV 对同一批子项反复打开和查询属性，可能每次都重新列出父目录。

分支将本次请求已取得的 VFS 节点按路径保存，供后续 Stat 和只读 OpenFile 复用。请求结束后释放记录。下一次请求仍遵守原有的 VFS 缓存设置。相关讨论见 [#10667](https://github.com/rclone/rclone/issues/10667) 和 [#10668](https://github.com/rclone/rclone/pull/10668)。该优化不改变分页方式，也不提供懒加载。

**回归**　`TestPropfindBoundedListingsAndFreshNextRequest` 使用本地后端、20 个文件、Depth 1 和零目录缓存。根目录与两层子目录的首次请求分别从 61 次、189 次后端 List 降到 1 次、3 次。测试还在两次请求之间重命名文件，确认第二次看到新名称。这里统计的是后端方法调用次数，实际云端 HTTP 请求数取决于后端分页等行为。

## 如何单独验证

在独立的 rclone 仓库切换到对应分支后运行以下命令。第 2、4 项还需运行 VFS 测试。使用 Linux 运行全部用例，部分测试沿用上游对 macOS 和 Windows 的构建限制。

```sh
go test -race -count=1 ./cmd/serve/webdav
go test -race -count=1 ./vfs
```

综合版额外保留跨功能测试，例如 `TestWebDAVFSStreamingAbort` 同时检查预期大小、输入中止与 HTTP 400。原版覆盖顺序和目录移动回退的对照测试也留在综合版。

## 附录　原版 rclone 与 Finder 的移动行为

下表描述通用移动路径。具体后端返回的错误会影响是否回退。

| 原生目录移动结果 | 原版 rclone |
|---|---|
| 移动成功 | 成功 |
| 网络错误 | 返回错误 |
| 权限不足 | 返回错误 |
| `ErrorCantDirMove` | 逐文件移动 |
| `ErrorDirExists` | 逐文件移动 |
| 未实现 DirMove | 逐文件移动 |

Finder 在部分覆盖场景会先发 DELETE。即使 Finder 只发送 COPY 或 MOVE，WebDAV 处理器也可能先删除目标。此时底层后端即便支持原子替换，也无法保护已经删除的旧目标。

这六项没有增加独立 DELETE 的挂载根保护。PUT 可声明长度，COPY 的源大小可从 VFS 节点获取。

| Finder 操作 | 默认行为 | WebDAV 请求 |
|---|---|---|
| 云盘内 A 文件夹拖到 B 文件夹 | 移动 | `MOVE` |
| 云盘内重命名文件 | 移动 | `MOVE` |
| 云盘内重命名目录 | 移动 | `MOVE` |
| Mac 本地拖入云盘 | 复制 | `PUT` |
| 云盘拖到 Mac 本地 | 复制 | `GET` |
| 按住 Command 从本地拖入云盘 | 移动 | `PUT`，成功后删除本地文件 |
| 按住 Command 从云盘拖到本地 | 移动 | `GET`，成功后 `DELETE` |
