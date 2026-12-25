# rclone 补丁

子模块 gitlink 固定在 `base` 中的上游提交。修复以源码差异和对应上游回归测试保存在本目录；不依赖未发布、无法 fetch 的本地子模块提交。

```sh
git submodule update --init --recursive
sh scripts/rclone-patches.sh --apply
sh scripts/rclone-patches.sh --check
```

应用后 `git status` 会显示 rclone 子模块工作区有修改，这是预期的补丁状态。主仓库跟踪补丁文件，不更新 gitlink。脚本先核对上游 HEAD，再检查是否已应用；无法匹配时退出，不 reset、不覆盖冲突。Compose 全部服务在运行命令前检查补丁，服务源代码卷保持只读。

当前 `0001-webdav-request-guards.patch` 包含：

- 流式 WebDAV PUT 接受标准 `Content-Length` 和 macOS WebDAVFS 在顺序写入时发送的 `X-Expected-Entity-Length`。重复、非法或冲突的预期长度在打开目标前返回 400。即使分块请求正常结束，收到的字节数也必须与声明一致。未声明长度的请求继续按流处理。
- 已知长度传给实现 `WithUploadSizeHint` 的后端。SJTU 只在源尺寸未知且实例和路径匹配时使用提示，并在暂存时再次核对实际长度。取消写入不会自动删除客户端先前通过独立请求创建的空文件。
- 后端通过 `UploadSizeLimit` 声明单文件上限时，超限请求在打开写句柄、读取正文和发出 `100 Continue` 前返回 413。未声明长度的请求继续由后端检查实际字节数。
- WebDAV Mkdir 在 VFS 已有资源时返回 os.ErrExist，使重复 MKCOL 返回 405；rclone 后端 Mkdir 仍保持幂等。
- PUT 在打开截断写句柄前检查 If-Match/If-None-Match 的星号、标签列表及强弱比较，条件不满足返回 412。
- PUT 在后端关闭写句柄返回 `os.ErrExist` 时将 x/net/webdav 的通用405修正为409；实现 `HTTPStatus() int` 的清洗后端错误保留明确的4xx/5xx状态，其中云端401转成挂载侧403，避免错误触发本地WebDAV认证挑战。其他不透明关闭错误仍返回405。响应仅在PUT完成前暂存，因此不会缓存GET下载内容。
- 流式 PUT 的请求上下文取消时，通知仍在写入或等待关闭的 VFS 上传任务。取消信号不会回滚远端已经提交的对象，结果不确定时仍需只读对账。中断后可用恢复工具处理未完成的会话。
- VFS 的流式写入管道由上传任务负责关闭。若后端提前拒绝，写入端能取得原有错误，避免通用的管道关闭错误掩盖 507 和 409。未识别的错误仍返回 405，不向客户端输出内部消息。
- 上游本地后端的 MKCOL、创建条件以及实体标签条件 HTTP 回归测试，先观察失败，再验证修复后通过。
- 项目采用单读写客户端模型，不再增加 `--exclusive-access`、Tbox 专用锁表或外部 WebDAV guard；请求级语义由 rclone 与 `x/net/webdav` 负责。

**边界：**这些检查使用 VFS 视图，不构成服务端原子条件写。外部客户端修改、缓存失效、其他修改方法的条件头及请求之间的竞争仍须验收。SJTU backend 的 ask 确认仍是新建文件的最终冲突保护；单客户端范围的顺序覆盖已通过显式实验开关开放，不具备跨客户端 CAS 保证。

重建验证已从上游 `git archive HEAD` 导出两个原文件，在临时目录应用补丁，并与当前工作区逐字节比较。上游完整 WebDAV 测试与真实服务的 13 项 HTTP 检查均曾通过；该轮旧格式运行记录已在证据协议统一时清理。这些结果不等于完整 Finder 验收。

注册器 overview 修复已经通过 rclone/rclone#9935 进入当前固定的上游提交；其旧格式实验记录已清理。本项目仍维护 WebDAV 请求保护、VFS 流式读写及通用移动安全补丁。

`--no-recursive-delete` 为另一个默认关闭的通用选项，目录删除改走非递归 VFS Remove。本项目 Compose 开启它以保护 rmdir 的非空语义。新增 HTTP 回归先复现默认 RemoveAll 删除子文件，再验证选项开启后非空 DELETE 为405、子文件保留、清空后删除204。


`0003-backend-move-overwrite.patch` 新增默认 false 的 `Features.MoveOverwrites`：后端声明后，通用 operations.Move 不再先删除已有目标。Mask 保守交集传播。补丁0001同时在 MOVE 请求上下文中推迟文件目标删除到后端 Move，Overwrite:F仍由协议层拒绝；目录目标不套用此文件能力。两层回归均先复现“后端拒绝但目标已丢失”，再验证旧目标保留、正常覆盖成功和默认行为不变。当前固定 HEAD 重放两个补丁并逐字节比较上游修改文件；能力名称不承诺服务端掉电原子性。


补丁0003还包含默认false的NoDirMoveFallback：后端拒绝目录移动时不再模拟逐文件移动；能力掩码按OR保留限制。SJTU因此可以按原生契约返回准确ErrorDirExists，同时保护已有目标及完整源树。operations回归先复现返回nil并搬走源子文件，再验证显式能力开启时保留源与目标。未声明能力的默认目录移动流程不变。

## 中断的 PUT 请求体

WebDAV adapter 现在无条件跟踪 PUT 请求体的实际字节数、结束和读取错误。短于/长于 Content-Length，或未知长度流读取失败时，文件 Close 使用 VFS `CloseWithError`，不能把异常当正常 EOF。正常零字节、已知长度和未知长度请求仍支持。这是通用错误传播修复，不承担 Tbox 的并发契约。

上游 `operations.Rcat` 在探测输入大小时曾忽略非 EOF 读取错误，将未填满的缓冲区继续送往 PutStream；即使取消上传，local backend 也可能先截断并删除旧目标。该修复及其 Rcat 回归已经通过 rclone/rclone#9937 进入当前固定的上游提交，因此不再由补丁0003重复携带。WebDAV HTTP 补丁仍覆盖短流、长流及未知长度断流的异常关闭路径。

补丁现在修改 5 个上游文件；更新基线后已重新运行 WebDAV 与 operations race 测试并通过。这不宣称所有后端的大流上传具备原子覆盖；SJTU 仍依赖完整本地 spool 后才上传的后端契约。Finder 的独立零字节 PUT 直接进入 rclone；保存期间允许零字节占位，完成后必须重开并核对完整内容。

## COPY 失败保护

文件覆盖 COPY 不再先 RemoveAll 目标，而是让 VFS/backend 的写入处理替换。Overwrite:F、WebDAV 锁检查仍由原处理器执行。COPY 输入的读取错误、提前 EOF 或长度不符会传到目标 CloseWithError，不能把前缀当正常完成。文件/目录类型冲突和已有目录替换明确拒绝；新目录递归复制仍支持，但尚不具备整树事务和失败回滚，不能把拒绝已有目录当成该验收场景已完成。

回归分别先复现“上传被拒绝前旧目标已删”和“源读取失败后目标变成前缀”；修复后覆盖成功、Overwrite:F、上传拒绝、源断流/短流、空文件、新目录及类型冲突均测试通过。源读取故障 fixture 额外断言确实调用了源 Open，避免用早期路由错误冒充故障覆盖。完整上游 WebDAV race 与项目 race/vet 通过。

COPY/MOVE 的同路径、祖先/后代、BaseURL 和 Destination 语义由固定版本的 rclone 与 `x/net/webdav` 处理。Tbox 不再叠加入口 guard；已确认的覆盖、源断流和部分目标缺陷仍由本补丁及上游回归保护。

## 读取句柄版本绑定

`0004-vfs-read-object-snapshot.patch` 将只读句柄绑定到打开时取得的 fs.Object；延迟打开、seek 重试和关闭时的 hash 核对均使用同一对象，避免目录刷新后切换版本。它依赖后端对象自身的版本约束，不宣称为所有可变后端提供不可变快照。回归覆盖延迟打开、强制重开和 hash 核对；新句柄仍看到新对象。

本项目两个直接 WebDAV 服务显式采用 `--dir-cache-time 0s`，使外部替换后的新请求重新获取元数据；代价是增加目录请求，仍须在 ST-018 量测。完整 VFS race 测试在容器普通用户下通过（root 会绕过上游只读权限用例），vet 通过。真实云端替换协议补充验证旧 ETag 返回412，新打开返回完整新版本。Finder UI 验收仍未完成。

## GET/HEAD 元数据错误

补丁 0001 也将支持 `ReadMimeType` 的后端对象类型传给 `http.ServeContent`。此前 `x/net/webdav` 仅在 PROPFIND 中读取对象的 MIME 类型，GET 和 HEAD 会按扩展名推测，无扩展名时还会读取文件开头。对应回归在 `backend/sjtu/test` 的 `TestWebDAVMetadataMimeType`，使用本机 HTTP 服务检查响应头和实际下载次数。

补丁0001保留 GET/HEAD 打开失败的具体语义：真正不存在仍为404，权限错误为403，其他不透明元数据错误为500，不再把所有失败报成文件不存在。只在错误响应写出头部前映射状态和通用错误正文，不缓存成功下载流、不输出后端错误详情。真实目录403故障返回403，清除后重新读取的完整SHA-256正确；上游GET/HEAD三类回归、完整WebDAV race/vet通过。故障发生在下载头部已经写出之后时仍只能中断流，不能把已发送的200改为403；此边界另有截断检测证据。

## 首次读取失败的响应头

补丁0001延迟GET成功响应头到首批正文写出；延迟打开失败且尚未写出正文时返回502，并清除成功表示的Content-Range/ETag等头部。成功下载仍直接流式传输，不缓冲整个文件。回归先复现完整GET返回200、单段Range返回206但没有内容，再验证明确失败与同一服务重新读取成功；HEAD、空文件和真正越界的416保持原行为。完整WebDAV race/vet通过。已经发送正文后的失败不能回改状态；Finder故障恢复仍需独立验收。

## ZIP 子目录相对路径

`0005-vfs-zip-relative-paths.patch` 直接移植自 [rclone 998c5d1](https://github.com/rclone/rclone/commit/998c5d1018dbb4f855d9f41f40c6177cbc80cc74)。下载子目录时，CreateZip 每层只追加当前目录名，避免将完整路径重复拼接。对应的 TestZipManySubDirs 核对完整条目集合和文件内容。升级固定版本包含该上游提交后可移除此补丁。

## macOS 和 Windows 的 WebDAV 测试环境

`0006-webdav-test-fixture.patch` 仅新增一个 Go 测试文件。上游 `webdav_test.go` 在 macOS 和 Windows 上因文件名映射差异而不参与编译，随之缺失的还有本地后端注册和回环监听地址。补丁在这两个系统上提供同样的初始化，让列表、元数据和读取错误测试可以直接运行。原有测试的构建条件、断言和运行时代码均保持不变。

## WebDAV 流式覆盖保护（0001）

仅在 WebDAV 的 PUT 和 COPY 目标使用 VFS 流式写句柄、目标已存在且后端声明 PartialUploads 时，当前句柄会隐藏 PutStream，让 Rcat 在完整读取输入后再调用 Put。小文件保存在内存中，超过阈值使用系统临时目录，多个并发覆盖的临时空间需求会累加。未修改共享的 Features。新建文件、普通 rcat、非 WebDAV 入口及不声明该属性的 SJTU 与 S3 均沿用原路径。最终写入失败或有其他写者时无法保证原子替换。回归用例为 TestWebDAVPartialOverwrite。

## 0007 · 单文件不可变检查的上游回移

固定基线还没有包含上游 [575633c](https://github.com/rclone/rclone/commit/575633cf6cd0ec80f25a0c9bc97cf7f5644fa21e) 和 [dc98c21](https://github.com/rclone/rclone/commit/dc98c216f2c83653a83cc0ed20175bd42b174939)。本补丁仅回移这两个提交及其测试，替换本项目先前的通用实现。指定 --immutable 时，单文件复制和移动拒绝修改已存在且需传输的目标，禁止同时使用 --no-check-dest。--copy-dest 也不能绕过保护。升级到包含两个提交的版本时移除该补丁。
