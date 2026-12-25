# 不挂载，直接复制并核对文件

在服务器上拉取数据集，或者把本地模型存到个人盘，可以直接用项目版的 `tboxrclone`。无需启动 WebDAV 服务，也无需挂载权限。当前入口注册了 `sjtu`、本地文件系统、SFTP、S3 和 crypt，跨后端示例见[首次使用](onboarding.md)，命令列表见 `tboxrclone help`。

## 准备

在仓库根目录执行。按 [README](../README.md) 初始化固定的 rclone 子模块并应用补丁。Linux 上安装仓库指定的 Go 工具链后可这样构建。

```sh
mkdir -p bin
go build -trimpath -o bin/tboxrclone ./cmd/tboxrclone
TBOX_BIN="$PWD/bin/tboxrclone"
```

macOS 上可直接使用 README 中的原生产物。Apple Silicon 用 `TBOX_BIN="$PWD/bin/tboxrclone-darwin-arm64"`，Intel 用 `amd64`。

按[凭据与配置](operations.md#凭据与配置)建立私有配置，修改凭据文件的绝对路径，先保持只读。下文使用与 macOS 启动脚本相同的默认配置和状态目录。若已有配置，请沿用原有路径。先卸载并停止同一空间的服务，再顺序执行命令。不要通过另建状态目录绕过所有权检查。

```sh
export RCLONE_CONFIG="$PWD/.secrets/rclone-macos.conf"
export RCLONE_CONFIG_SJTU_STATE_DIR="$PWD/.state/sjtu"
export RCLONE_SJTU_OWNERSHIP_DIR="$PWD/.state/owners"
mkdir -p -m 700 "$RCLONE_CONFIG_SJTU_STATE_DIR" "$RCLONE_SJTU_OWNERSHIP_DIR"
"$TBOX_BIN" version
```

## 拉到本地

把 `sjtu:实验资料/run-01` 换成已有、可读的个人盘目录，把目标设为本地新目录。

```sh
remote='sjtu:实验资料/run-01'
dest='./run-01'
"$TBOX_BIN" lsf "$remote"
"$TBOX_BIN" copy "$remote" "$dest" &&
  "$TBOX_BIN" check "$remote" "$dest" --download --one-way
```

`copy` 复制目录中的内容。[check --download --one-way](https://rclone.org/commands/rclone_check/) 会逐个读取源文件和目标文件进行比较，额外消耗流量。它允许目标中有额外文件。若要把多余文件也视为差异，去掉 `--one-way`。检查报错时请保留源数据。

## 上传新版本

仅在了解[写入边界](product-boundaries.md)后，在隔离目录启用 `lab_writes`。首次写入会绑定非空远端根。已有绑定时必须沿用原来的根。以下例子假定 `sjtu:mac_cloud` 是指定写根，`./run-02` 是本地非空目录，远端 `run-02` 尚不存在。

```sh
root='sjtu:mac_cloud'
"$TBOX_BIN" mkdir "$root" &&
  "$TBOX_BIN" copy ./run-02 "$root/run-02" &&
  "$TBOX_BIN" check ./run-02 "$root/run-02" --download --one-way
```

上传前请核对当前配置的 `max_upload` 与 `max_spool`，默认值见[运行配置](runtime-configuration.md)。完成的暂存副本也会占用预算。释放空间请按[恢复说明](operations.md#查看和恢复未决操作)处理已提交记录。上传后端已对本次写入回读校验，额外的目录检查还会核对被跳过的源文件。

## 当文件变了，大小却一样

当前后端不支持写入原始修改时间，也没有向 rclone 提供通用内容哈希。实测两份同名的 16 字节文件只有一个字母不同，默认 `copy` 跳过传输并成功退出，`check --download` 检出了差异。请优先采用新版本名，避免将命令成功等同于内容一致。

如果你已经核对源和目标、备份了旧版，并明确允许覆盖，仅对需要替换的文件开启 `lab_overwrite` 并使用 [--ignore-times](https://rclone.org/docs/#ignore-times-i) 强制传输。该开关会跳过相等性判断，请勿对整个目录盲目使用。

```sh
"$TBOX_BIN" copyto ./run-02/model.txt "$root/run-02/model.txt" --ignore-times &&
  "$TBOX_BIN" check ./run-02 "$root/run-02" --download --one-way
```

若必须保留原文件时间，可先在本地归档，回读核对后再解包并检查时间。归档也受单文件和暂存上限约束。同一路径请顺序修改，避免其他客户端同时写入。
