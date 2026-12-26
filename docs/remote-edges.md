# SFTP 与 S3 互传和中断测试

当前已移除 WebDAV 流式覆盖缓冲。SFTP 大文件覆盖中断后允许旧文件缺失，仍要求拒绝短流、不留下残缺文件。以下数据是历史对照。

## 无补丁上游对照

基准取自子模块锁定的 `b93b73bcb08fc981fac11b24218aaf205eb0c656`。用 git archive 导出原始源码，核对 2633 个文件后单独编译。Linux arm64 回环实验固定用该程序提供 SFTP 和 S3，切换 WebDAV 服务和 copyto 客户端。未使用真实 Finder 或云账户。WebDAV 关闭 VFS 缓存。每组 4 个长度分别为 5、102400、1048593、6291473 字节。分块请求的 X-Expected-Entity-Length 或普通请求的 Content-Length 比实际多 94 字节，后者在发送后半关闭 TCP 写端。每次检查底层文件，不能只检查 HTTP 状态。

| 对已有文件的操作 | 纯上游 | 原 0001、0003 至 0006 | 当时版本 |
|---|---|---|---|
| 分块 PUT → SFTP | 201，4 次仅留前缀 | 400，两轮分别丢失 2、3 个文件 | 400，全部保留旧内容 |
| 短请求体 → SFTP | 405，4 次仅留前缀 | 405，两轮分别丢失 1、2 个文件 | 405，全部保留旧内容 |
| 分块 PUT → S3 | 201，4 次仅留前缀 | 400，全部保留旧内容 | 400，全部保留旧内容 |
| 短请求体 → S3 | 405，4 次仅留前缀 | 405，全部保留旧内容 | 405，全部保留旧内容 |
| copyto --immutable，两端各测异长和同长强制传输 | 全部覆盖 | 全部覆盖 | 全部拒绝，旧内容完整 |

另在 macOS arm64 回环上做单项对照。仅应用 0003 与纯上游的 20 项记录完全一致。在 0003 上加入旧版 0001 后，两种中断各有 3 次 SFTP 文件消失。旧版 0001 引用了 0003 定义的 MoveOverwrites，因此两组均保留 0003。

原有数据被截断在上游即可复现。SFTP 文件消失是本项目增加中断处理后出现的回归，复现受时序影响。当时 0001 仅对 WebDAV PUT、COPY 已有目标且后端声明 PartialUploads 的流式写入启用缓冲。超过内存阈值会占用服务端临时空间。最终向 SFTP 写入阶段的网络故障、磁盘写满及并发覆盖仍无原子性保证。通用 rcat 路径保持上游行为。

0007 仅回移上游 [575633c](https://github.com/rclone/rclone/commit/575633cf6cd0ec80f25a0c9bc97cf7f5644fa21e) 和 [dc98c21](https://github.com/rclone/rclone/commit/dc98c216f2c83653a83cc0ed20175bd42b174939)。另一个独立问题是 Rcat 初读时可能吞掉输入源显式返回的 io.ErrUnexpectedEOF，已单独提交 [rclone #10740](https://github.com/rclone/rclone/pull/10740)。它不覆盖已经进入流式上传的中断。

当时版本的 20 项对照均保留旧内容。严格回归矩阵通过 43/43，WebDAV 矩阵通过 70/70。下列探针只记录观察值，不能代替上述两组门禁。将 NEW 设为容器可读的当前 Linux 可执行文件路径，在仓库根目录执行。

```sh
set -eu
: "${NEW:?set NEW to the Linux binary path}"
mkdir -p .state
LAB=$(mktemp -d .state/compare.XXXXXX)
git -C "${RCLONE_UPSTREAM_DIR:?指定包含历史提交的 rclone 仓库路径}" archive b93b73bcb08fc981fac11b24218aaf205eb0c656 | tar -x -C "$LAB"
(cd "$LAB" && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o vanilla .)
for BIN in "$LAB/vanilla" "$NEW"; do
  docker compose -p tbox19compare run --rm --entrypoint python3 go-tests \
    scripts/ci/remote_edges.py "$BIN" --fixture-binary "$LAB/vanilla" --probe-overwrites
done
```

## 历史记录 · 初版 0007 复测（已替换）

Linux arm64 本地复测程序 SHA-256 为 `288e09485fa9d5dc5405da7ae8d179154b5af76e880e2a697954ea7dbffaa6a1`。沿用下述回环环境和 43 项测试矩阵，三轮 129 项次全部通过。提前结束的分块 PUT 均返回 400，旧文件完整且新文件未出现。6 MiB + 17 字节组增加正常重传并检查服务端完整内容。单文件不可变冲突必须返回非零并明确报告 immutable，两个后端均保留原内容。发布流程现在对解压的 Linux amd64 程序运行此脚本。

以下为移除缓冲保护前的实验。目标存在且后端声明 PartialUploads 时，大流先写入服务主机临时目录，完整接收后再调用 Put。需要足够的临时空间。最终 Put 遇到 SSH 断线、服务端写满或并发外部写入时，仍无法保证原子替换。不要把本次结果外推到这些场景。

## 修复前基线

本地 v0.0.1 完整版 Linux arm64，程序 SHA-256 为 `f495083334aa8caae239d44848cbad50b96a846a23926237ae091b535cd366d5`。用独立 Compose 容器内的 serve sftp 和 serve s3 对临时目录提供回环服务。每轮独立生成测试密钥和文件。按 evidence 的场景设计协议测试，没有连接真实实验室服务器、AWS 或交大云盘，没有使用 Finder，也不替代原系统验收。

三轮各 43 项，分别通过 36、35、37 项。21 次失败集中在以下两处。

## ST-008-F 提前结束的分块 PUT

通过 serve webdav、VFS 缓存关闭，声明 X-Expected-Entity-Length 比实发长度多 94 字节，分别向已有路径和新路径写入。所有短写均返回 HTTP 400，新路径未暴露残件。下表统计旧文件消失次数，同时以 GET 404 和服务端文件不存在确认。

| 实发字节 | SFTP | S3 |
|---:|---:|---:|
| 5 | 0/3 | 0/3 |
| 102399 | 0/3 | 0/3 |
| 102400 | 2/3 | 0/3 |
| 102401 | 1/3 | 0/3 |
| 1048593 | 3/3 | 0/3 |
| 6291473 | 3/3 | 0/3 |

默认 100 KiB 附近结果有波动。对照组将 streaming-upload-cutoff 提至 8 MiB 后，6291473 字节用例三次保留旧文件。增加缓冲只改变触发条件。固定上游 fs/operations/operations.go 的 Rcat 在读满缓冲后可以开始流式写入，backend/sftp/sftp.go 的 Object.Update 直接截断目标，读取失败时尝试删除目标。修复前避免用 WebDAV 直接覆盖 SFTP 已有文件。建议先写同目录临时文件，确认完整后再按服务器支持的原子替换语义提交。

## ST-013-F 同名文件保护

两端单文件 copyto --immutable 面对长度不同的目标，以及同长并指定 --ignore-times 时，合计 12/12 次退出码为 0，远端和底层文件均读回新内容。固定上游 cmd/copyto 的单文件路径调用 operations.CopyFile，moveOrCopyFile 在需要传输时缺少目录同步路径的 Immutable 冲突检查。目录 copy --immutable 的异长冲突均拒绝。单文件 --ignore-existing 在本次已有目标测试中均跳过，仍需内容核对，不能视为原子防覆盖。

## 其他通过项

双向目录复制使用 11534353 字节确定性数据、空文件和带中文、空格、符号及 emoji 的嵌套路径。通过 check --download 与独立读回。两端均通过未知长度输入、等长强制更新、跨 5 MiB 分片边界读取、0/1/50/51/1000 项列表。SFTP 拒绝删除非空目录。S3 未启用目录标记，rmdir 对虚拟前缀返回成功，完整复核对象未丢失。此处仅验证内容保留。

## 复现

使用已打补丁的工作树及上述测试包。脚本在任一断言失败后继续其余场景，最后返回非零。下例使用复测程序，发布包可替换为对应的 Linux 可执行文件。

```sh
docker compose -p tbox19onboard run --rm --entrypoint python3 go-tests \
  scripts/ci/remote_edges.py .state/guards/tboxrclone
```

## WebDAV → SFTP 和 WebDAV → S3 对照测试

使用 Linux arm64 解压程序，关闭 VFS 缓存并禁止递归删除。每个后端分别执行 29 项常规 WebDAV 检查和 6 项提前 EOF 检查。固定 SFTP 和 S3 服务端为补丁 0007 前的版本，只切换提供 WebDAV 的进程。另加一轮所有进程均使用新版本的检查。

| WebDAV 版本 | SFTP/S3 服务端版本 | WebDAV → SFTP | WebDAV → S3 |
|---|---|---:|---:|
| 修复前，第 1 轮 | 修复前 | 32/35 | 35/35 |
| 修复后，第 1 轮 | 修复前 | 35/35 | 35/35 |
| 修复前，第 2 轮 | 修复前 | 33/35 | 35/35 |
| 修复后，第 2 轮 | 修复前 | 35/35 | 35/35 |
| 修复后 | 修复后 | 35/35 | 35/35 |

五轮常规检查记录的 128 条 HTTP 方法、路径、状态码序列逐条一致。覆盖目录列表、Unicode 和转义路径、空文件、固定长度与分块覆盖、跨分片 Range、条件写入、COPY、MOVE、LOCK/UNLOCK 和删除。检查响应内容及存储目录实际文件。旧版只在 SFTP 提前 EOF 时出现旧文件丢失，两轮均在 1048593 和 6291473 字节复现，第一轮还在 102400 字节复现。修复后旧文件均保留。该结果不覆盖第三方服务实现、真实 Finder 或其他缓存模式。

复现时在仓库根目录执行，BASE 与 NEW 必须指向容器能读取的二进制。对照组预期失败。省略 --fixture-binary 可验证同一版本的全部进程。

```sh
BASE=.state/full-verified/TboxRclone-v0.0.1-linux-arm64/tboxrclone
NEW=.state/guarded-dist/TboxRclone-v0.0.1-linux-arm64/tboxrclone
docker compose -p tbox19onboard run --rm --entrypoint python3 go-tests \
  scripts/ci/remote_edges.py "$BASE" --webdav-only
docker compose -p tbox19onboard run --rm --entrypoint python3 go-tests \
  scripts/ci/remote_edges.py "$NEW" --webdav-only --fixture-binary "$BASE"
```
