# 安装、配置与文件互传

## 安装与校验

到 [GitHub 发布页](https://github.com/NytePlus/TboxRclone/releases) 选择实际存在的 `v0.0.x` 预览版。同一版本下载 `SHA256SUMS` 和一个 `TboxRclone-版本-平台.tar.gz`。若尚无对应资产，请按仓库 README 从源码构建。预览包不含 macFUSE 支持，使用复制命令或 WebDAV 无需 FUSE。Windows 进展见 [#22](https://github.com/NytePlus/TboxRclone/issues/22)。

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

进入解压目录使用下文的 `./tboxrclone`。第二个程序用于检查和恢复本地日志，操作前先停止同空间服务并阅读[运维说明](operations.md)。

## 配置个人空间

先通过受信任的登录流程取得自己的用户令牌（UserToken）。本程序不代办 SSO。用私有编辑器将单行原文保存到新文件，例如用户私有目录中的 `user-token`，目录权限 0700、文件 0600。不要将令牌粘贴到配置向导、命令行、环境变量或工单。不要启用 HTTP 转储或记录带查询串的代理日志。

```sh
umask 077
export RCLONE_CONFIG="$HOME/.config/tboxrclone/rclone.conf"
mkdir -p "$(dirname "$RCLONE_CONFIG")"
./tboxrclone config
```

新建远端配置，名称填 `sjtu`，类型选 `sjtu`。在 `user_token_file` 只填文件绝对路径，`state_dir` 留空，跳过高级设置。向导从默认交大 HTTPS 端点获取个人空间，确认 `library_id`、`space_id` 和状态路径后保存。默认状态目录位于系统用户配置目录下的 `TboxRclone/state/<空间摘要>`，请保留它和同级的 owners 注册表。已有部署沿用原配置文件、state_dir、ownership_dir 和写根，不能另建目录绕过恢复。原有显式 ID 加 token_file 仍可用，user_token_file 优先。刷新时 ID 不符会拒绝，认证失败请检查文件权限和有效期，不要清空 ID 强行切换账号。

```sh
./tboxrclone about sjtu: --json
./tboxrclone lsf sjtu: --max-depth 1
```

这两步只读云端，本地会建立所有权记录。默认写入关闭。以下新建上传示例仅供完成自检后在独占、已有的实验目录试用，先确认没有其他写者、未决操作或同空间服务。首次启用写入会绑定非空写根，之后必须沿用。默认仅对指定进程开启创建。直接覆盖示例单独启用覆盖。使用新目标名，保留源文件。遇到中断或冲突先检查日志，勿删状态重试。上传受磁盘、max_upload 和 max_spool 限制。

## 拉到本地

把 `sjtu:models/run-01` 换成已有、可读的个人盘目录，把目标设为本地新目录。

```sh
remote='sjtu:models/run-01'
dest='./run-01'
./tboxrclone lsf "$remote"
./tboxrclone copy "$remote" "$dest" &&
  ./tboxrclone check "$remote" "$dest" --download --one-way
```

`copy` 复制目录中的内容。[check --download --one-way](https://rclone.org/commands/rclone_check/) 会逐个读取源文件和目标文件进行比较，额外消耗流量。它允许目标中有额外文件。若要把多余文件也视为差异，去掉 `--one-way`。检查报错时请保留源数据。

## 上传新版本

仅在了解[写入边界](../design/product-boundaries.md)后，在隔离目录启用 `lab_writes`。首次写入会绑定非空远端根。已有绑定时必须沿用原来的根。以下例子假定 `sjtu:models` 是指定写根，`./run-02` 是本地非空目录，远端 `run-02` 尚不存在。

```sh
root='sjtu:models'
./tboxrclone mkdir "$root" --sjtu-lab-writes --retries 1 &&
  ./tboxrclone copy ./run-02 "$root/run-02" --sjtu-lab-writes --immutable --retries 1 &&
  ./tboxrclone check ./run-02 "$root/run-02" --download --one-way
```

上传前请核对当前配置的 `max_upload` 与 `max_spool`，默认值见[运行配置](configuration.md)。完成的暂存副本也会占用预算。释放空间请按[恢复说明](operations.md#查看和恢复未决操作)处理已提交记录。默认持久化上传使用 CRC64 校验。额外的目录检查会读取两端内容，包括被跳过的文件。

## 当文件变了，大小却一样

当前后端不支持写入原始修改时间，也没有向 rclone 提供通用内容哈希。同名等长的文件即使内容不同，默认 `copy` 也可能跳过并成功退出。请优先采用新版本名，避免将命令成功等同于内容一致。

如果你已经核对源和目标、备份了旧版，并明确允许覆盖，仅对需要替换的文件开启 `lab_overwrite` 并使用 [--ignore-times](https://rclone.org/docs/#ignore-times-i) 强制传输。该开关会跳过相等性判断，请勿对整个目录盲目使用。

```sh
./tboxrclone copyto ./run-02/model.txt "$root/run-02/model.txt" --sjtu-lab-writes --sjtu-lab-overwrite --ignore-times --retries 1 &&
  ./tboxrclone check ./run-02 "$root/run-02" --download --one-way
```

若必须保留原文件时间，可先在本地归档，回读核对后再解包并检查时间。归档也受单文件和暂存上限约束。同一路径请顺序修改，避免其他客户端同时写入。

## 通过官方 rclone 连接 WebDAV

终端一保持服务运行。仅下载时去掉写入选项并加 `--read-only`。下例只适合可信的单用户主机，本机其他进程也能访问未认证的回环端口。共享机器使用受保护的 `--htpasswd` 文件和访问控制，跨主机用 SSH 隧道或受认证的 HTTPS，切勿把无认证服务暴露到网络。

```sh
./tboxrclone serve webdav sjtu:models --addr 127.0.0.1:8686 \
  --vfs-cache-mode off --sjtu-lab-writes
```

终端二使用官方 `rclone config` 的独立私有配置。新建 `drive`，类型选择 `webdav`，URL 填 `http://127.0.0.1:8686/`，服务商（`vendor`）选择 `other`。按服务设置输入认证信息。再建 `sftp-lab`，选择 `sftp`，设置实验室主机、用户、已核实的 known_hosts_file 和 SSH 密钥代理。也可用已有的 S3 远端配置或指向受控目录的加密远端配置（`crypt`）。保护配置文件及密钥，密码混淆不能替代权限控制。

```sh
rclone copy sftp-lab:/models drive:run-01 --immutable --retries 1 &&
  rclone check sftp-lab:/models drive:run-01 --download --one-way
rclone copyto drive:run-01/model.bin sftp-lab:/exports/model-01.bin --ignore-existing --retries 1
```

单文件导出请使用新文件名。`--ignore-existing` 会跳过已有目标，仍须核对内容。

这里 drive 根对应交大云盘的 models。上传数据从实验室服务器经过官方 rclone 所在主机、WebDAV 服务所在主机，再进入云盘，下载方向相反。核对会重新读取两端内容，允许目标有额外文件。同名等长文件可能被复制跳过，核对失败请保留两端并排查。

## 使用定制版直接复制

先停止上述服务。在项目版的私有配置中另建 sftp-lab，使用同一写根，选择没有冲突的目标。数据经过运行 tboxrclone 的主机，无需 WebDAV。用 `./tboxrclone help backends` 确认版本注册了需要的后端。

```sh
./tboxrclone copy sftp-lab:/models sjtu:models --sjtu-lab-writes --immutable --retries 1 &&
  ./tboxrclone check sftp-lab:/models sjtu:models --download --one-way
./tboxrclone copyto sjtu:models/model.bin sftp-lab:/exports/model-02.bin --ignore-existing --retries 1
```

命令注册不会开启 SJTU 的写入、覆盖、移动或删除权限。sync、bisync、move 和 purge 可能删除数据，尤其要检查其他后端的权限。上述复制示例不需要这些命令。这些命令尚未通过真实 SJTU 数据的完整恢复验收。尤其不要用 move 代替跨后端复制与内容核对，源端删除由源后端控制。先在隔离目录用 `--dry-run` 预览操作。

## 定制版的功能范围

项目版在上游 backend/all、cmd/all 和 lib/plugin 的基础上注册 SJTU。通过 `./tboxrclone help backends`、`./tboxrclone help` 和 `./tboxrclone serve --help` 查看实际可用功能。平台和构建标签仍决定挂载等功能是否可用。预览包关闭 CGO，不支持动态加载 Go 插件。需要插件时须在支持的平台使用 CGO 和兼容的工具链、依赖及编译选项自行构建。上游加载器仅在 Linux 和 macOS 的非 gccgo 构建上扫描 `RCLONE_PLUGIN_PATH` 指定目录中的 `librcloneplugin_*.so`。插件在启动时执行，只使用可信目录。预览包请取消该变量，避免加载失败提示。

请使用本项目的发布包或从源码升级。即使拼错命令时上游提示运行 `selfupdate`，也请勿用它升级定制版。`selfupdate` 和 `self-update` 会阻止原地覆盖、覆盖已有文件和调用 deb/rpm 安装。加 `--check` 查询上游版本，或用 `--output` 指定新文件另存官方程序。官方程序不包含 SJTU 或定制的 WebDAV 功能。
