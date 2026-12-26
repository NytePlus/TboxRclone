# 交大云盘 API 约束

产品使用范围见[单客户端并发约束](concurrency-contract.md)。本文只记录当前后端依赖的接口和安全约束；实验运行状态以验收清单为准。

## 1. 来源与边界

- **C**：原 Tbox 客户端源码中的调用或 DTO，不代表当前部署已验证。
- **F**：交大公开网页前端中的接口定义，不代表当前账户有权限或功能已启用。
- **S**：公开 `smh-js-sdk@1.0.16` 定义，可能比交大部署更新。
- **V**：登录后在隔离空间验证；结论只适用于记录的服务版本和条件。

Tbox 参考基线为 `4537e22adf241158783fe26661b8081f9bc45e94`。C 主要来自原 Tbox 项目的 `Modules/Tbox/Services/TboxService.cs` 和 `Modules/Tbox/Models`；F 来源为[交大前端](https://pan.sjtu.edu.cn/js/index.41e36dd0.js)；S 来源为 [npm 包](https://www.npmjs.com/package/smh-js-sdk)与[公开 SDK 仓库](https://cnb.cool/tencent/cloud/smh/smh-javascript-sdk)。这些外部定义只用于交叉核对，实际请求和响应必须由当前测试重新验证。

SDK 生成代码中的 `#1`、`#2` 等是路径字面量中的 fragment，不能当作服务器路径后缀。清单保留原文并另给去 fragment 的路径。本文的 `?info` 等表示 action 查询键，实际是否需要值 `1` 应按部署验证，不能只拼接参数名就假定通用。

### 文件锁与租约专项核对

[腾讯 SMH 功能表](https://www.tencentcloud.com/zh/document/product/1283/75313)列出文件锁定，描述的是限制无权限人员编辑或覆盖。[交大云盘文件操作手册](https://pan.sjtu.edu.cn/pandoc/file-operation.html)未列出获取、续租或释放单文件租约的操作。

- 已登录网页版，在个人空间隔离实验目录选中已存在的 9 MB `recovery.bin`，检查右键菜单、工具栏“更多”和详情。可见下载、分享、重命名、收藏、删除、移动和复制，未见锁定、解锁、签出或租期。未修改文件。该观察不覆盖团队空间、协作空间、管理员或在线文档编辑器。
- 检查首页引用的 68 个 JS 文件（入口 `index.41e36dd0.js`）。`SyncFolderLocked` 对应同步盘锁定；`isLocked` 命中轮播控件，`history-item-checkout` 是历史版本复选框。未识别出普通文件的租约操作。
- 核对 [smh-js-sdk 1.0.16](https://www.npmjs.com/package/smh-js-sdk/v/1.0.16)。`Locked: 423` 是 HTTP 状态枚举，`lock/unlock` 用于本地互斥，`releaseLock` 用于读取流。未找到单文件租约方法。

后续只读核对中，团队空间一个 PDF 的右键菜单提供下载、分享、收藏、权限申请和复制，未见锁操作。该样本无法代表有编辑权限的账号。协作空间没有已加入的群组，未创建群组。

| 候选机制 | 对单文件租约的限制 |
|---|---|
| [交大同步盘](https://pan.sjtu.edu.cn/pandoc/sync.html) | PC 客户端按文件夹创建同步任务，允许两端保存后再处理冲突。不能从 SyncFolderLocked 推出普通文件独占。已有 local_sync_id 实验见下文 |
| [SMH 令牌](https://intl.cloud.tencent.com/zh/document/product/1283/75415) | ClientId 可以区分同一用户的端，Period 控制自动续期。签发需要媒体库密钥，公开契约没有按文件排他授予的保证 |
| [上传确认](https://intl.cloud.tencent.com/zh/document/product/1283/75440) | ConfirmKey 识别上传会话。ask 处理重名，不能据此拒绝过期持有者对已有对象的写入 |

**接入结论**　当前普通账号没有已验证的原生文件租约可供 backend 使用。未执行服务端锁竞争实验。若运营方提供接口，使用隔离文件和同账号独立会话 A、B 验证三步。A 获取并续期时 B 不能抢占，分别记录读取、写入、移动和删除结果。停止 A 心跳后 B 应能接管。B 提交新版后，A 使用仍有效的身份凭据尝试延迟 confirm 和释放旧租约，服务端必须拒绝旧操作且 B 的文件和租约保持不变。已签发的下载链接需单独测试。保留单客户端约束。

## 2. 认证、路径、错误模型

基址 `https://pan.sjtu.edu.cn`。以下记 `L=libraryId`、`S=spaceId`、`P=按段编码的相对路径`、`K=confirmKey`；所有 `{L}/{S}` 均来自空间凭据，不硬编码。`/user/v1/space/1` 的 `1` 是现有项目的部署常量，也要在多组织场景验证。

| 方法与路径 | 输入 | 现有响应/用途 | 证据 |
|---|---|---|---|
| GET `/user/v1/sign-in/sso-login-redirect/xpw8ou8y` | JAAuthCookie；auto_redirect/from/custom_state | 经 SSO 回调得到 code；可能发生跳转 | C |
| POST `/user/v1/sign-in/verify-account-login/xpw8ou8y` | type=sso、credential=code、device_id | userToken、status/message | C |
| POST `/user/v1/space/1/personal` | user_token | libraryId、spaceId、accessToken、expiresIn | C |
| GET `/user/v1/space/1` | user_token | 空间额度 | C |
| GET `/user/v1/organization` | user_token | 组织/用户信息数组 | C |

数据 API 一般使用 `access_token`；F 中部分定义还带 `user_id`、`space_org_id`。SDK 的 `library_secret` 属于另一种权限入口，不是普通用户接入所需凭据。禁止把 UserToken、AccessToken、签名 URL 写入日志/证据文件。不同凭据的缓存按用户与空间隔离；按 expiresIn 提前刷新并合并并发刷新。401/403 不统一当成“不存在”，也不无限刷新重试。SSO code 交换不是普通可重放读操作。

路径逐段 URL 编码一次，保留层级 `/`，JSON 内容用序列化器，不能把源路径插进 JSON 字符串。测试空格、中文、引号、反斜线、`% # ? +`、emoji、NFC/NFD、大小写冲突。Tbox 的 CreateDirectory 路径未统一按段编码，Copy/Move 源路径手拼 JSON，不能直接搬入 Go。

保留 HTTP 状态、服务端 code/status/message、请求标识与重试分类。2xx 仍需检查业务状态；异步 taskId/202 只代表受理。404 区分对象、目录、上传会话或任务不存在。已发现的 SDK 冲突约定是 HTTP 409 + `SameNameDirectoryOrFileExists`，交大错误码须补录实测。

## 3. 当前 Tbox 数据接口

下表省略共同的 `access_token`。部分调用与重放已有有限 V 实验；完整原子性、持久性和幂等性契约仍未证明，见真实接口实验。

| 方法与路径 | 参数/请求体 | 响应重点 | 来源/注意 |
|---|---|---|---|
| GET `/api/v1/directory/{L}/{S}/{P}?info` | 无 | type/name/path/size、eTag、crc64、modificationTime；文件 DTO 有 versionId | C；GetItemInfo/FileInfo/FolderInfo 共用 |
| GET `/api/v1/directory/{L}/{S}/{P}` | page/page_size/order_by=name/order_by_type=asc | 目录内容与分页信息 | C；现有调用每页 50 串行读取 |
| PUT `/api/v1/directory/{L}/{S}/{P}` | conflict_resolution_strategy=ask | 状态/错误 | C；重复建目录不等于新建成功 |
| GET `/api/v1/file/{L}/{S}/{P}` | Range: bytes=start-end | 内容流；验证 200/206/416、Content-Range | C；可重试但必须固定版本 |
| PUT `/api/v1/file/{L}/{S}/{P}` | strategy=overwrite，JSON `{}` | domain/path/headers/confirmKey 等上传参数 | C；简单上传初始化，不是直接上传内容 |
| POST `/api/v1/file/{L}/{S}/{P}?multipart` | strategy=rename；`{"partNumberRange":[1,2]}` | confirmKey、uploadId、domain/path、expiration、parts 的签名 headers | C+实测；片号是明确列表（[1,3] 不包含 2），客户端每批最多 50 片；实测 50/51 个授权均可返回，硬上限未证实 |
| PUT `https://{domain}{path}?uploadId=...&partNumber=N` | 返回的签名 headers + 分片字节 | HTTP 状态；应记录分片 ETag/大小 | C；数据面 URL 来自服务端，不自行猜测 |
| POST `/api/v1/file/{L}/{S}/{K}?renew` | `{"partNumberRange":[...]}` | 新的分片授权 | C+实测；返回相同 K/uploadId/path 的逐片新授权；续期不等于已传内容持久化 |
| GET `/api/v1/file/{L}/{S}/{K}?upload` | 现有代码额外 no_upload_part_info=1 | confirmed/path/type/uploadId/parts 等 DTO | C+F；DTO 有字段不代表该参数下实际返回 |
| POST `/api/v1/file/{L}/{S}/{K}?confirm` | strategy=overwrite；可选 `{"crc64":"十进制字符串"}` | path/name/size/eTag/crc64/时间/isOverwrittened | C；实测 ask 初始化允许同名会话，最终 confirm 冲突返回 409；错误 content_cas 覆盖保护被忽略 |
| DELETE `/api/v1/file/{L}/{S}/{P}` | permanent=0 | 204 或 recycledItemId | C；删除到回收站 |
| PUT `/api/v1/file/{L}/{S}/{目标P}` | strategy=ask；`{"from":"源路径"}` | path | C；服务端移动，目录不可据此推定可靠 |
| PUT 同上 | strategy=ask；`{"copyFrom":"源路径"}` | path | C；复制不保证单请求同步完成 |

`GetFileInfo(path, historyId)` 的 historyId 在当前请求构造中没有使用，因此当前封装并未真正提供历史版本读取。size/CRC64 常为 JSON 字符串；Go 使用 int64/uint64 或保留字符串，不能经浮点转换损失精度。ETag 不能直接当作 MD5；CRC64 的多项式、初始值、反射和编码均需与服务端已知向量核对。

## 4. 新发现的高价值能力

| 优先级 | 接口 | 参数/意义 | 证据 |
|---|---|---|---|
| P0 | DELETE `/api/v1/file/{L}/{S}/{K}?upload` | 取消上传；已测重复取消和 confirm 竞争：204 不代表撤销发布，已确认文件可保留而 K 消失 | F+S |
| P0 | GET `/api/v1/file/{L}/{S}/{K}?upload` | 实测必须 no_upload_part_info=1；仍返回已上传分片列表 | C+F+S |
| P0 | GET `/api/v1/task/{L}/{S}/{taskIdList}` | 查询异步状态，不把受理当完成 | F+S |
| P0 | PUT `/api/v1/directory/{L}/{S}/{目标P}` | copyFrom + strategy；目录专用复制 | F+S |
| P0 | PUT 同上 | from + strategy；目录专用移动 | S；F 普通移动定义走 file 路径 |
| P0 | DELETE `/api/v1/directory/{L}/{S}/{P}` | permanent、directory_only；验证能否服务器端保证只删空目录 | S |
| P0 | 文件 confirm/move/copy/delete 等的 content_cas；info 的 with_content_cas | 候选条件写保护；实测错误条件在删除、覆盖 confirm、移动源/目标均被忽略，不能用作并发保护 | S |
| P0 | info 的 with_inode；GET `/api/v1/inode/{L}/{S}/{Inode}` | 候选稳定身份，用于移动结果核对 | S |
| P1 | HEAD `/api/v1/file/{L}/{S}/{P}` 与 `/directory/...` | 快速状态/权限检查；不能代替 GET 校验内容 | F+S |
| P1 | GET `/api/v1/file/{L}/{S}/{P}?info` | 下载信息/签名地址；history_id 等；减少内容代理开销 | F+S |
| P1 | 目录 GET 的 marker/limit | 避免仅依赖 offset page；是否快照一致仍待测 | F+S；S 另定义 by-marker/by-page |
| P1 | GET `/user/v1/history/{organizationId}/{S}/history-list/{P}` | user_token/page/space_org_id；可选 page_size/排序 | F |
| P1 | POST `/api/v1/directory-history/{L}/{S}/latest-version/{historyId}` | 历史版本恢复 | F+S |
| P1 | GET `/api/v1/directory-history/{L}/{S}/history-list/{P}` | SDK 数据面历史列表，和上面的 user API 不混用 | S |
| P1 | POST `/user/v1/recycled/{organizationId}/list` | user_token；可选空间过滤、分页 | F |
| P1 | POST `/user/v1/recycled/{organizationId}?restore` | recycledItems 数组；细项结构待抓取验证 | F |
| P1 | GET `/api/v1/recycled/{L}/{S}`、POST `.../{recycledItemId}?restore` | SDK 数据面回收站查询与恢复；支持恢复冲突策略 | S |
| P1 | GET `/api/v1/fs-journal/{L}/{S}/{dirNode}` | syncId；ssn_marker/journal_marker/journal_limit | F |
| P1 | `/api/v1/fs-journal/{L}/{S}/{dirNode}/fs/{relativePath}` | F 定义 HEAD、GET/info、列举、简单/分块上传；ssn/syncId；上传 body 可含 modificationTime | F |
| P1 | GET `/api/v1/fs-delta/{L}/{S}/cursor` 和 `/delta` | cursor/limit 增量日志，候选 ChangeNotify 实现 | S；不要与 fs-journal 当作同一协议 |
| P2 | GET `/api/v1/file-deletion-check/{L}/{S}/{Inode}` | 删除状态核对 | S |
| P2 | GET `/api/v1/task-result/{L}/{S}/{taskId}` | 新版任务结果接口 | S |

此外 SDK 还有 batch、share、search、favorite、quota、usage、HLS 等接口；管理组织、永久清空、历史清理和分享权限不属于最小网盘后端范围。

没有找到足以证明普通数据接口支持原子 compare-and-swap、POSIX fsync、持久锁或完整 xattr 的交大实测材料。`content_cas` 名称和 `ssn` 参数只构成调查线索。

## 5. 幂等性与结果未知

“重复请求最终同名同内容”弱于“只执行一次”：重放仍可能多出版本、回收站项、计费或异步任务。HTTP 方法不能替代服务端语义证明。

| 操作 | 重试原则 | 网络中断后的核对 |
|---|---|---|
| info/list/quota | 带退避可重试；列表需去重/检测分页漂移 | 读取不是时间点快照 |
| Range 下载 | 绑定内容版本/校验器；206 起止必须一致 | 云端已变更则中止该次拼接并重新开始 |
| 初始化上传 | 不盲目重复；第一次可能已生成 K 但响应丢失 | 本地 op_id 不能强行让远端幂等；未知孤儿等待发现/过期 |
| 分片 PUT | 仅同 uploadId、partNumber、相同字节重试，先验证覆盖规则 | 查询实际分片 size/ETag；重放必须从头读取该块 |
| renew | 用已有 K 续期；刷新签名后重试，不重新建整任务 | 续期结果/原 K 是否有效 |
| confirm | 响应丢失进入 Unknown；不马上再初始化/覆盖 | 先查 upload 状态，再查实际返回路径、身份、大小/完整内容 |
| abort | 只针对本次已知 K；确认竞争时不得转为 DELETE 正式路径 | 查询 confirmed/最终文件与会话是否已终止；实测 confirm 后 abort 可 204、K 404、正式文件仍 200 |
| mkdir | 同一次父目录创建可由多个上传共享。明确冲突时只读检查同名项是否为目录 | 刷新父目录，区分目录、文件和查询失败 |
| Move、DirMove、Rename | 一次提交，禁止预删目标和逐文件回退 | 刷新源和目标的父目录。仅源 404 或同名同大小都不能推断历史结果 |
| 服务端 Copy | 同一请求只提交一次，不能在丢响应后转为本地上传 | 正常完成时检查精确路径回执和目标元数据，异常时刷新目标 |
| Delete、Rmdir、Purge | 文件和目录都只请求回收，不自动重放 | 刷新父目录，必要时查看回收站。重建的同名对象可能属于另一版本 |

退避只适用于允许重试的读请求和具有专门恢复规则的上传分片。写请求遇到超时或 5xx 时可能已执行，刷新 token 也不能作为重发依据。

## 6. 崩溃一致性设计契约

### 上传

Journal 记录操作 ID、空间、写入根、目标、覆盖前身份、预期长度、摘要、K、uploadId、分片及提交状态。流式上传没有本地正文。持久化上传先同步对应数据，再发布分片状态。记录通过临时文件、同步、原子替换与父目录同步发布，不保存长期凭据或签名 URL。

常规上传经历 `Prepared` 或 `Staging`、`InitSent`、`Uploading`、`CommitSent` 和 `Committed`。具体阶段依上传模式而异。提交响应丢失时保留 `CommitSent` 或 `Unknown`，仅查询原会话和目标。明确取消未发布的会话经过 `AbortSent`，终止后记 `Aborted`，无法确认时保留 `AbortUnknown`。禁止删除正式路径来代替取消。

覆盖不得先删旧对象。客户端不能据此推断云端发布有掉电原子性。跨盘移动包含目标写入和源删除，须在目标完整且达到约定持久边界后才能删源。VFS 接受缓存或 Finder 显示完成均无法单独证明云端已确认。

### 原生云端操作

WebDAV DELETE 按 rclone VFS 的顺序先删子项再删目录。文件和空目录分别写入 `delete` 和 `rmdir` 元数据记录。发送前写入 `DeleteSent`，明确成功或拒绝写入 `Committed` 或 `Rejected`，结果未知写入 `DeleteUnknown`。收到任务 ID 后在第一次轮询前保存。按任务 ID 或原路径只读核对，不自动重放。

创建目录、原生 Purge、服务端复制、移动和重命名不创建 Journal、正文副本或目录清单。检查业务状态和操作需要的回执。文件移动只补查目标元数据，目录移动直接使用目录接口。单次请求不代表已经证明服务端在内部故障时能原子完成。

收到 `202` 却缺少有效 `taskId` 时，返回结果未知。收到有效 `taskId` 后，客户端最多轮询 30 秒。任务 ID 必须匹配。任务进行中继续 GET，明确失败返回错误，部分成功、无法解析或缺失必需回执都不能报成功。`204` 可表示普通删除或移动完成。服务端 Copy 需要精确目标路径，Purge 需要回收站 ID。

Ctrl+C 或 SIGTERM 可中止等待，无法撤销已提交的云端操作。SIGKILL 后上传、逐项删除和旧版遗留记录有持久恢复信息。其他操作恢复连接后按需重新查询，用户确认前不要重试。外部改动可能改变可见结果，刷新失败不能解释为对象消失。详见[职责边界](product-boundaries.md#三方职责)。

## 7. SDK schema 核对

- SDK 1.0.16 `directory-api.js` 对 `directory_only=1/true` 的解释是“只删除目录对象本身，不级联删除子文件和子目录”。这不是“非空目录返回错误”的保证；仍须验证子项可达性与并发创建竞态。当前 Rmdir 在独占子树并确认目录为空后才发送请求。
- `multipart-upload-file201-response.d.ts` 声明顶层 `headers`、`uploadId`，没有分片签名 `parts` 字段；而已有 Tbox 研究使用分片授权列表。真实交大实例已确认使用逐片 parts 映射，不能直接照搬该 SDK。
- `get-file-upload200-response-parts-inner.d.ts` 定义已上传分片字段为 `PartNumber/LastModified/ETag/Size`（注意大小写）。不能与初始化返回的签名字段混用。
- `complete-file-upload-request.d.ts` 支持 `localCreationTime/localModificationTime`；这些是本地时间元数据，不等同于服务端 modificationTime，不应直接宣称支持 rclone SetModTime。
- `complete-file-upload200-response.d.ts` 的覆盖标识为 `isOverwritten`，与已有研究记录的 DTO 拼写不同；实际解析应以交大响应为准。

SDK schema 不能覆盖交大部署差异；签名分片映射、上传状态参数和条件字段必须由隔离环境重新验证。

## 8. 小文件恢复和创建竞争的部署结论

简单上传 K 调用 `renew`：空 body 返回 400 `ParamInvalid`；提供 `partNumberRange:[1]` 返回 404 `NotMultipartUpload`。因此不能假设简单上传也可续签。0 字节和 4 字节文件均已通过单片 multipart 的初始化、PUT、confirm、完整读回；后端默认使用可续签的持久化 multipart。显式设置 `upload_mode=simple` 后，仅对已知正长度、至多 1 MiB 的新文件试用简单上传。详见[模式和中断恢复](rclone-reuse.md)。

两个先初始化的同目标 ask 会话中，第一个 confirm 200，第二个 confirm 409 `SameNameDirectoryOrFileExists`，独立读取保持第一个内容。初始化现有文件 ask 仍 201，不能把初始化成功当作预留文件名；必须在 confirm 处继续使用 ask 并处理冲突。

错误 `content_cas` 在 overwrite confirm 中返回 200 并实际替换内容；移动同时提供错误 query `content_cas` 和 body `contentCas` 也返回 200、源路径 404。这些实测不支持条件覆盖/条件移动。目录专用移动返回 204 并保留子文件，但其并发/未知结果契约仍未证明。`fs-delta/cursor` 在所测部署返回 404。

## 9. 中止响应不能单独证明未发布

实测顺序：confirm 200 → abort 204 → K 查询 404，但正式路径仍 200 且内容完整。反向 abort 204 → confirm 404/UploadNotFound → K 和正式路径均 404。并发请求观察到 confirm 200 + abort 204（文件存在），或 confirm 404/UploadIncomplete + abort 204（文件不存在）。错误码不同不能被合并成同一种结果。

客户端只在持久化 abort 意图后，确认 K 不存在且正式路径不存在，才将任务标为 Aborted；这是观测到的可用性结论，不是“从未发布”或“所有暂存对象物理清空”的保证。若 K 消失但正式文件存在，保留 AbortUnknown 和完整 spool；不得为满足用户取消而删除正式路径。对已发送 confirm 的任务先只读对账，已提交任务拒绝中止。对 Prepared 的取消纯本地，不调用远端。

### 空间令牌 local_sync_id 补充

前端声明 personal 和 token/{spaceId} 两个 POST 空间令牌接口支持 `local_sync_id`。隔离登记实验中，本地 ID 和服务端 syncId 两组输入均可获得令牌，但均未产生 inode/ssn，目录 localSync 为 null。此参数的同步语义未验证，不能用于宣称 CAS。

### 目录游标类型

当前部署的 `nextMarker` 在跨页时为 JSON 非负整数，不能只按字符串解码，也不能经过 float64 中转。客户端保留其精确十进制表示作为下一次 marker，并兼容 SDK 描述的不透明字符串游标。

### 回收站 ID 与恢复（真实隔离样本）

`recycledItemId` 实际可为 JSON 整数；Go 必须兼容整数和字符串且不能经 float64 转换。文件和空目录删除记录保存服务端返回的 ID。原生 Purge 只在内存中处理回执，验收工具独立查询隔离夹具的回收站条目。回归额外使用 9007199254740993 验证不会丢精度。

`GET /api/v1/recycled/{L}/{S}?limit=100` 实测 200，返回 `totalNum` 和 `contents`。本次只匹配一项：`originalPath` 是包含文件名的完整路径数组，size 为十进制字符串，recycledItemId 为整数，另有 removalTime、remainingTime、authorityList。列表分页及保留时长契约仍未验证。

仅对已匹配的本次测试条目调用 `POST /api/v1/recycled/{L}/{S}/{ID}?restore=1&conflict_resolution_strategy=ask&restore_path_strategy=originalPath`，body `{}`：原路径已有重建文件时返回 409，重建文件不变。随后改为 `rename` 返回 200 和最终 path，恢复在原实验目录下自动改名；独立下载的旧内容 SHA-256 正确，原路径的新内容仍完整。没有使用 overwrite 或 fallbackToRoot，也没有操作其他回收站条目。见 恢复证据（旧格式证据已清理）。

恢复属于修改操作，响应丢失不得盲目重放 rename，否则可能产生重复副本；本次尚未验证恢复丢响应/异步任务。客户端未提供产品级自动恢复命令，接口实验不代替 Finder 删除/撤销验收。

### 路径名称编码补充

URL percent-encoding 不能让服务端接受禁止的名称。真实目录探测拒绝 `? " < > : * |`；后端使用独立的可逆名称编码后才逐段 URL 编码。恢复日志保持云端编码路径，不能按当前配置再次编码。原始 SDK 拒绝无效 UTF-8，避免 JSON 静默替换名称字节。
