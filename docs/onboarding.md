# 从预览包开始使用

## 安装与校验

到 [GitHub Releases](https://github.com/NytePlus/TboxRclone/releases) 选择实际存在的 `v0.0.x` 预览版。同一版本下载 `SHA256SUMS` 和一个 `TboxRclone-版本-平台.tar.gz`。若尚无对应资产，请按仓库 README 从源码构建。预览包不含 macFUSE 支持，使用复制命令或 WebDAV 无需 FUSE。Windows 进展见 [#22](https://github.com/NytePlus/TboxRclone/issues/22)。

| uname -s | uname -m | 平台 |
|---|---|---|
| Darwin | arm64 | darwin-arm64 |
| Darwin | x86_64 | darwin-amd64 |
| Linux | x86_64 | linux-amd64 |
| Linux | aarch64 或 arm64 | linux-arm64 |

在空目录中放入下载的两个文件，按实际版本和平台修改前两行。校验失败就停止，勿绕过系统安全提示。校验和只能检查文件与清单是否一致，务必核实发布来源。

```sh
version=v0.0.1
platform=darwin-arm64
(
  set -eu
  dir=TboxRclone-$version-$platform
  archive=$dir.tar.gz
  awk -v f="./$archive" '$2 == f {print; n++} END {exit n!=1}' SHA256SUMS > selected.sha256
  case "$platform" in
    darwin-*) shasum -a 256 -c selected.sha256 ;;
    linux-*) sha256sum -c selected.sha256 ;;
    *) exit 1 ;;
  esac
  tar -xzf "$archive"
  "./$dir/tboxrclone" version
  "./$dir/tbox-state" -help
)
```

进入解压目录使用下文的 `./tboxrclone`。第二个程序用于检查和恢复本地日志，操作前先停止同空间服务并阅读[运维说明](https://github.com/NytePlus/TboxRclone/blob/main/docs/operations.md)。

## 配置个人空间

先通过受信任的登录流程取得自己的 UserToken。本程序不代办 SSO。用私有编辑器将单行原文保存到新文件，例如用户私有目录中的 `user-token`，目录权限 0700、文件 0600。不要将令牌粘贴到配置向导、命令行、环境变量或工单。不要启用 HTTP 转储或记录带查询串的代理日志。

```sh
umask 077
export RCLONE_CONFIG="$HOME/.config/tboxrclone/rclone.conf"
mkdir -p "$(dirname "$RCLONE_CONFIG")"
./tboxrclone config
```

新建 remote，名称填 `sjtu`，类型选 `sjtu`。在 `user_token_file` 只填文件绝对路径，`state_dir` 留空，跳过高级设置。向导从默认交大 HTTPS 端点获取个人空间，确认 `library_id`、`space_id` 和状态路径后保存。默认状态目录位于系统用户配置目录下的 `TboxRclone/state/<空间摘要>`，请保留它和同级的 owners 注册表。已有部署沿用原配置文件、state_dir、ownership_dir 和写根，不能另建目录绕过恢复。原有显式 ID 加 token_file 仍可用，user_token_file 优先。刷新时 ID 不符会拒绝，认证失败请检查文件权限和有效期，不要清空 ID 强行切换账号。

```sh
./tboxrclone about sjtu: --json
./tboxrclone lsf sjtu: --max-depth 1
```

这两步只读云端，本地会建立所有权记录。默认写入关闭。以下上传示例仅供完成自检后在独占、已有的实验目录试用，先确认没有其他写者、未决操作或同空间服务。首次启用写入会绑定非空写根，之后必须沿用。仅对指定进程开启创建，保持覆盖、移动、删除和递归回收关闭。使用新目标名，保留源文件。遇到中断或冲突先检查日志，勿删状态重试。上传受磁盘、max_upload 和 max_spool 限制。

## 定制版的功能范围

项目版在上游 backend/all、cmd/all 和 lib/plugin 的基础上注册 SJTU。通过 `./tboxrclone help backends`、`./tboxrclone help` 和 `./tboxrclone serve --help` 查看实际可用功能。平台和构建标签仍决定挂载等功能是否可用。预览包关闭 CGO，不支持动态加载 Go 插件。需要插件时须在支持的平台使用 CGO 和兼容的工具链、依赖及编译选项自行构建。上游加载器仅在 Linux 和 macOS 的非 gccgo 构建上扫描 `RCLONE_PLUGIN_PATH` 指定目录中的 `librcloneplugin_*.so`。插件在启动时执行，只使用可信目录。预览包请取消该变量，避免加载失败提示。

请使用本项目的发布包或从源码升级。即使拼错命令时上游提示运行 `selfupdate`，也请勿用它升级定制版。`selfupdate` 和 `self-update` 会阻止原地覆盖、覆盖已有文件和调用 deb/rpm 安装。加 `--check` 查询上游版本，或用 `--output` 指定新文件另存官方程序。官方程序不包含 SJTU 或项目补丁。

## 通过官方 rclone 连接 WebDAV

以下 WebDAV 服务使用 SJTU 后端。如改用 SFTP，关闭 VFS 缓存时，大文件流式覆盖会先在服务主机的临时目录收完整输入，需预留每个并发覆盖文件的全部空间。输入提前结束会保留旧文件。后续传到 SFTP 时网络中断仍可能损坏旧版，重要数据请用新文件名。

终端一保持服务运行。仅下载时去掉写入选项并加 `--read-only`。下例只适合可信的单用户主机，本机其他进程也能访问未认证的回环端口。共享机器使用受保护的 `--htpasswd` 文件和访问控制，跨主机用 SSH 隧道或受认证的 HTTPS，切勿把无认证服务暴露到网络。

```sh
./tboxrclone serve webdav sjtu:models --addr 127.0.0.1:8686 \
  --vfs-cache-mode off --no-recursive-delete --sjtu-lab-writes
```

终端二使用官方 `rclone config` 的独立私有配置。新建 `drive`，类型 webdav，URL 填 `http://127.0.0.1:8686/`，vendor 选 other。按服务设置输入认证信息。再建 `sftp-lab`，选择 sftp，设置实验室主机、用户、已核实的 known_hosts_file 和 SSH 密钥代理。也可用已有的 S3 remote 或指向受控目录的 crypt remote。保护配置文件及密钥，密码混淆不能替代权限控制。

```sh
rclone copy sftp-lab:/models drive:run-01 --immutable --retries 1 &&
  rclone check sftp-lab:/models drive:run-01 --download --one-way
rclone copyto drive:run-01/model.bin sftp-lab:/exports/model-01.bin --ignore-existing --retries 1
```

单文件导出请使用新文件名。定制版已修复单文件 `copyto --immutable` 对待覆盖目标的检查。其他版本可能缺少此保护。`--ignore-existing` 会跳过已有目标，退出成功也可能没有复制，仍需核对内容。它无法防止并发写入。

这里 drive 根对应交大云盘的 models。上传数据从实验室服务器经过官方 rclone 所在主机、WebDAV 服务所在主机，再进入云盘，下载方向相反。核对会重新读取两端内容，允许目标有额外文件。同名等长文件可能被复制跳过，核对失败请保留两端并排查。

## 使用定制版直接复制

先停止上述服务。在项目版的私有配置中另建 sftp-lab，使用同一写根，选择没有冲突的目标。数据经过运行 tboxrclone 的主机，无需 WebDAV。用 `./tboxrclone help backends` 确认版本注册了需要的后端。

```sh
./tboxrclone copy sftp-lab:/models sjtu:models --sjtu-lab-writes --immutable --retries 1 &&
  ./tboxrclone check sftp-lab:/models sjtu:models --download --one-way
./tboxrclone copyto sjtu:models/model.bin sftp-lab:/exports/model-02.bin --ignore-existing --retries 1
```

命令注册不会开启 SJTU 的写入、覆盖、移动或删除权限。sync、bisync、move 和 purge 可能删除数据，尤其要检查其他后端的权限。上述复制示例不需要这些命令。这些命令尚未通过真实 SJTU 数据的完整恢复验收。尤其不要用 move 代替跨后端复制与内容核对，源端删除由源后端控制。先在隔离目录用 `--dry-run` 预览操作。
