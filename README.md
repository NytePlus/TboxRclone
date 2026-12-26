# TboxRclone

TboxRclone 是内置交大云盘实验性后端的完整定制版 rclone。它注册固定上游版本在当前平台和构建选项下提供的全部后端与命令。运行 `tboxrclone help backends` 和 `tboxrclone help` 查看实际列表。

**升级请使用本项目发布包或重新构建。** 定制版阻止 `selfupdate` 原地覆盖。其 `--check` 查询的是上游 rclone，`--output` 只能将不含 SJTU 的官方程序另存为新文件。

macOS 用户可以直接运行原生 WebDAV 服务并使用系统文件管理器挂载，日常使用可独立于 Docker。

想在 Linux 或 macOS 上直接拉取数据、上传新版本，可参考[不挂载，直接复制并核对文件](docs/user/getting-started.md#拉到本地)。**同名等长的修改可能被默认复制跳过**，重要数据请按内容核对。

用 `tboxrclone about sjtu:` 查看当前空间容量，添加 `--json` 可取得字节数。后端还支持读取 MIME 元数据和同空间服务端复制。上传默认保留可恢复的本地副本。轻量上传和整目录回收的条件见[后端能力与配置边界](docs/design/architecture.md)。

## 首次使用

[预览包安装、SHA-256 校验、交互配置与实验室服务器互传](docs/user/getting-started.md)涵盖 macOS 和 Linux 的 amd64、arm64。压缩包内可直接阅读 onboarding.md。可直接用项目版在不同后端间复制，也可用官方 rclone 连接本地 WebDAV。以下保留源码构建和显式配置方法。

## 构建 macOS 版本

构建时 Go 会按 [go.mod](go.mod) 自动下载 [NytePlus/rclone](https://github.com/NytePlus/rclone/tree/ceca990657c5a41edf078aa5dd544633f04dd459)。WebDAV、VFS 改动和对应回归测试在该定制仓库维护。

构建原生 WebDAV 版本：

```sh
sh scripts/build-macos-webdav.sh
```

Apple Silicon Mac 会在没有 Go 时自动下载并校验固定的 Go 1.26.0，缓存只保存在项目的 `.state/native-build`。构建结果是：

```text
bin/tboxrclone-darwin-arm64
bin/tbox-state-darwin-arm64
```

脚本最后会输出程序版本和 SHA-256。Intel Mac 需要预先安装 Go 1.26.0，或通过 `TBOX_GO=/absolute/path/to/go` 指定工具链；产物名为 `bin/tboxrclone-darwin-amd64`。

## 配置

先创建私有配置目录，再将空间访问令牌以单行原文写入 `.secrets/access-token`：

```sh
mkdir -p .secrets
chmod 0700 .secrets
# 写入 access-token 后执行：
chmod 0600 .secrets/access-token
```

创建 `.secrets/rclone-macos.conf`：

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
lab_purge = false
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

`token_file` 必须是本机绝对路径；`library_id` 和 `space_id` 必须属于同一空间。默认配置只读。

**实验性内容：`lab_writes`、`lab_overwrite`、`lab_move`、`lab_delete` 和 `lab_purge` 分别控制写入、直接覆盖、原生移动、删除和原生整目录回收。五项默认均为 `false`；了解风险并阅读[产品功能边界](docs/design/product-boundaries.md)后，可在专用目录中按需启用。启动命令中的 `sjtu:<remote-path>` 同时是唯一的写权限边界；首次启用写入时请选择 `sjtu:mac_cloud/` 这类非空远端根。**

**WebDAV COPY 和 MOVE 覆盖文件时会先删除旧目标。后续复制或移动失败时，旧目标可能缺失，系统不会自动恢复。**

**WebDAV 目录覆盖会逐项删除旧目录内容，中断可能导致部分删除。** 文件和目录可相互替换。关闭 `lab_overwrite`、`lab_purge` 或 `lab_move` 都不能阻止预删除。要禁止删除，请关闭 `lab_delete`。WebDAV COPY/MOVE 后续失败时不会自动恢复旧目录。详见[删除与覆盖权限](docs/user/operations.md#webdav-删除与覆盖)。

**上传、单文件删除和空目录删除使用 [操作日志](docs/design/product-boundaries.md#操作日志的范围)。** WebDAV 删除非空目录时由 rclone 逐项处理，`DELETE /` 也可能清空挂载根。即使 `lab_purge=false`，启用 `lab_delete` 也允许这个操作。中断可能造成部分删除。同空间原生移动、改名、复制和删除不备份正文。操作中断后先[刷新云端状态](docs/user/operations.md#原生操作中断后如何确认)，服务不会自动重发这类请求。

持久化上传默认使用 `verify_mode = fast`，通过云端原生 CRC64 检测传输差错。需要完整下载并比对 SHA-256 时设置 `verify_mode = strict`。fast 仅计算分片 CRC64，按顺序和实际长度合并整文件 CRC64。恢复沿用操作日志中的校验方式，无模式的旧记录按 strict 处理。显式启用 simple 或 multipart 后，实际走流式路径的新文件始终完整回读并比对 SHA-256。详见[运行配置](docs/user/configuration.md)。

## 启动并挂载

在一个终端中启动原生 WebDAV 服务：

```sh
scripts/run-macos-webdav.sh 'sjtu:<remote-path>'
```

服务以前台方式监听 `127.0.0.1:8686`，运行状态、所有权记录和 VFS 临时目录保存在项目的 `.state/`。保持该终端运行；需要停止服务时按 `Ctrl-C`。需要更换本机端口时，同时设置启动端的 `TBOX_WEBDAV_ADDR` 和挂载端的 `TBOX_WEBDAV_URL`，两者都只允许回环地址，例如：

```sh
TBOX_WEBDAV_ADDR=127.0.0.1:9686 scripts/run-macos-webdav.sh 'sjtu:<remote-path>'
TBOX_WEBDAV_URL=http://127.0.0.1:9686/ python3 scripts/mount-webdav-macos.py mount
```

在另一个终端中使用 macOS 自带的 WebDAV 文件系统挂载：

```sh
python3 scripts/mount-webdav-macos.py mount
python3 scripts/mount-webdav-macos.py check
```

默认挂载点为：

```text
/private/tmp/tboxrclone-webdav-<uid>
```

也可以在挂载前用 `TBOX_WEBDAV_MOUNT=/absolute/path` 指定其他项目外目录。挂载点应位于项目和 `.state` 之外。

使用结束后先卸载，再停止 WebDAV 服务：

```sh
python3 scripts/mount-webdav-macos.py unmount
```

配置续期、未决操作恢复和使用限制见[文档索引](docs/README.md)。
