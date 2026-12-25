# 配置、启动与恢复

根目录 [README](../README.md) 提供最短的原生构建和 macOS 挂载流程。日常使用不需要 Docker；Docker Compose 仅用于开发和测试。

## 凭据与配置

将空间 access token 保存为 `.secrets/access-token`，内容为单行原文，权限为 `0600`。`library_id` 与 `space_id` 必须来自同一空间。

原生配置 `.secrets/rclone-macos.conf`：

```ini
[sjtu]
type = sjtu
library_id = <libraryId>
space_id = <spaceId>
token_file = /absolute/path/to/TboxRclone/.secrets/access-token
lab_writes = false
lab_overwrite = false
lab_move = false
lab_delete = false
max_upload = 8G
max_spool = 16G
request_timeout = 2m
read_chunk_size = 16M
verify_mode = fast
verify_concurrency = 4
read_retries = 2
read_retry_delay = 200ms
transfer_retries = 3
transfer_retry_delay = 1s
multipart_part_size = 4M
multipart_concurrency = 4
multipart_batch_size = 50
max_active_mutations = 4
```

可选的 `user_token_file` 会用于取得个人空间 access token，并在过期前刷新；刷新结果必须匹配配置的 library 和 space。access token 只缓存在内存中。仅配置 `token_file` 时，每次请求都会重新读取，因此可以原子替换文件更新凭据。SSO 交互登录不在当前范围。

## 原生启动与挂载

构建当前 Mac 架构的服务和恢复工具：

```sh
sh scripts/build-macos-webdav.sh
```

启动服务：

```sh
scripts/run-macos-webdav.sh 'sjtu:<remote-path>'
```

启动脚本默认使用 `.secrets/rclone-macos.conf`，并把持久状态、所有权注册和 VFS 临时目录分别放在 `.state/sjtu`、`.state/owners` 和 `.state/vfs`。可以通过 `TBOX_RCLONE_CONFIG`、`TBOX_STATE_DIR`、`TBOX_OWNERSHIP_DIR` 和 `TBOX_VFS_CACHE_DIR` 覆盖，但状态与所有权路径必须始终保持一致。监听地址可通过 `TBOX_WEBDAV_ADDR` 配置，挂载端必须用 `TBOX_WEBDAV_URL` 指向同一个回环地址。

挂载、核对和卸载：

```sh
python3 scripts/mount-webdav-macos.py mount
python3 scripts/mount-webdav-macos.py check
python3 scripts/mount-webdav-macos.py unmount
```

默认挂载点是 `/private/tmp/tboxrclone-webdav-<uid>`。可通过 `TBOX_WEBDAV_MOUNT` 选择其他项目外路径。每次服务重启后都应重新挂载并执行 `check`，不能仅凭目录存在判断挂载有效。

## 大文件与取消

已有配置里的 `max_upload` 和 `max_spool` 会覆盖新版本默认值。修改前先检查未决记录并正常卸载，确认同一服务已经退出，再使用原状态目录启动和挂载。暂存预算是逻辑上限。请给本地暂存、macOS 客户端缓存和其他应用留出实际磁盘空间。

- 单文件超限返回 HTTP 413。客户端声明的大小已超限时，服务在读取正文前就会拒绝请求。暂存额度或磁盘不足返回 507。已提交但尚未释放的副本也占用预算。只对已核对的已提交记录使用下方的 `-prune-committed`。
- 服务器核对标准长度和 WebDAVFS 提供的 `X-Expected-Entity-Length`。收到的字节不足或过多时，流式 PUT 会中止。没有任何长度声明、以正常 EOF 结束的流无法与有意上传的小文件区分。
- Finder 可以先单独创建空文件，再上传正文。取消后如看到零字节占位文件，先核对云端大小和本地原件，再决定是否移入回收站。替换操作也可能先移走旧文件，重要内容请另用新文件名上传，校验后再处理旧版。
- 如果界面提示文件正在使用，先关闭占用程序，再检查未决记录。没有正在写入或待恢复的任务时，可以按上节正常卸载并重新挂载以刷新视图。不要强制卸载、清空回收站或删除 journal 来解锁。
- 新上传默认使用 `fast`。本地只算分片 CRC64，按编号和实际字节数合并整文件 CRC64。每片写入 Journal 后才上传，服务端返回分片 CRC64 时必须与本地一致。Confirm 携带整文件 CRC64，成功后检查上传会话、目标、长度、ETag 和云端 CRC64。Info 缺少 CRC64 时读取首字节响应头，空文件读取空响应。仍缺失或不匹配则报错，保留 Journal，禁止重发 Confirm。
- `strict` 会在提交后完整读取云端内容。分段请求绑定同一 ETag 并按原始字节顺序计算 SHA-256。单段读不完时可减小 `read_chunk_size`。已提交但校验未完成的任务应先做只读对账。
- 模式只影响新任务。旧版 Journal 缺少模式时按 strict 恢复，已保存双摘要的旧 fast 任务仍核对两项。fast 中断后如果分片 PUT 的回执丢失，服务端列表无法提供 CRC64，恢复时会重新发送该编号的相同分片。明确的 HTTP 400 BadCrc64 记录为 Rejected，保留本地数据。
- 大文件写入时，macOS 可能在后台仍上传分片时返回成功。保留本地原件，等对应记录进入 `Committed` 并核对大小后再断开挂载、删除源文件或覆盖同名目标。先前创建的空文件也可能有单独的成功记录。

## 状态所有权

原生启动脚本使用 `.state/owners` 作为所有权注册目录。服务与恢复命令必须使用同一个绝对 `state_dir` 和 `ownership_dir`。

一个空间首次绑定后，更换 `state_dir` 会被拒绝，避免绕过未决数据。跨宿主迁移没有自动流程；不要删除所有权文件强行启动。

## 查看和恢复未决操作

恢复前必须停止正在运行的 WebDAV 服务。Apple Silicon 使用以下命令；Intel Mac 将文件名中的 `arm64` 改为 `amd64`。

查看状态：

```sh
RCLONE_SJTU_OWNERSHIP_DIR="$PWD/.state/owners" \
  bin/tbox-state-darwin-arm64 -state-dir "$PWD/.state/sjtu"
```

只读对账已经发送的提交：

```sh
RCLONE_SJTU_OWNERSHIP_DIR="$PWD/.state/owners" \
  bin/tbox-state-darwin-arm64 \
  -state-dir "$PWD/.state/sjtu" \
  -library-id '<libraryId>' -space-id '<spaceId>' \
  -token-file "$PWD/.secrets/access-token" -reconcile '<operation-id>'
```

显式恢复仍有效的分片会话：

```sh
RCLONE_SJTU_OWNERSHIP_DIR="$PWD/.state/owners" \
  bin/tbox-state-darwin-arm64 \
  -state-dir "$PWD/.state/sjtu" \
  -library-id '<libraryId>' -space-id '<spaceId>' \
  -token-file "$PWD/.secrets/access-token" -resume '<operation-id>'
```

恢复会重新验证 spool、远端会话和已确认分片，只补传缺失分片。已提交或结果未知的操作只允许只读对账；不会重发 confirm、初始化、删除或 abort。

`-abort <operation-id>` 只中止绑定的上传会话，不删除正式文件，也不自动清理本地数据。`-prune-committed <operation-id>` 可在服务停止后释放已提交操作的本地 spool，同时保留 journal 回执。
