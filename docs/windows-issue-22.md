# Windows 文件系统适配与验证（#22）

初始基线为 `4133cff`，已整合 #24 的 `origin/main 2827631`，rclone 子模块固定在 `b93b73bc`，已执行
`sh scripts/rclone-patches.sh --apply` 和 `--check`。修复前的 Windows
[单元测试和静态分析](https://github.com/NytePlus/TboxRclone/actions/runs/51616977834/job/159543026064)
及[集成测试](https://github.com/NytePlus/TboxRclone/actions/runs/51614959345/job/159536279929)
仍为失败。该次 CLI 未构建成功，HTTP 验收未执行。

## 实现边界

- Unix 继续使用 flock、O_NOFOLLOW、设备号和 inode，以及文件与目录同步。
  Windows 用 LockFileEx 锁定同一字节。共享传输允许并行，恢复、实例所有权和配额预留各自使用独占锁。
  锁文件不共享删除权限，退出或关闭句柄后由系统释放锁。配额核算从打开的文件句柄读取预留长度。
- Windows 源文件用卷序列号和文件索引填充原有 device 和 inode 字段。检查最终路径组件的重解析点，
  在读取前后比较当前路径和已打开的文件，并保留长度、修改时间和恢复时的 SHA-256 校验。
  源文件仍须由调用者保持不可变。
- Windows 状态、所有权和凭据应放在有私有继承权限的本地 NTFS 目录中。
  所有者和允许访问的主体限当前用户、SYSTEM 和本机 Administrators。
  允许仅供继承的 CREATOR OWNER。空指针 DACL、无法识别的 ACE 和额外授权都会被拒绝。
  Windows CI 单独创建私有临时目录。负面凭据测试显式授予 Everyone 读取权。
- Windows 发布前同步文件，再以 MoveFileEx 的 REPLACE_EXISTING 和 WRITE_THROUGH 在同目录替换。
  直接创建的暂存数据、写入根和所有权绑定在关闭前刷新真实文件。删除操作只确认系统接受删除，
  不保证突然断电后目录项不会重现。Windows 显式调用 SyncDir 返回 errors.ErrUnsupported。
  不创建额外的同步标记文件。Unix 仍对父目录执行 fsync。
  发布后发生错误仍按结果不确定处理。未做断电、网络卷或其他文件系统验证。
- Finder 样本在 Windows 上用全角双引号和问号，保留全部 13 个文件。仅 Unix 运行文件系统 FIFO 子例。
  链接、同内容同时间戳替换、打开后替换、进程退出、并发预留与并发发布均保留测试。

## 整合 #24 前的本机验证

使用独立 Compose 项目 `tboxissue22ffbe` 和仓库固定的 Go 1.26.0 镜像。
宿主机已先检查补丁。测试只用本地模拟服务和回环地址。

| 环境 | 结果 |
| --- | --- |
| Linux 容器 | 通过 `go test -race -count=1 -timeout=12m -skip '^Test(Live.*\|BackendContract)$' ./...` 和 `go vet ./...` |
| Linux 容器 | 单独通过 `go test -race -count=1 -timeout=12m -run '^TestBackendContract$' ./backend/sjtu/test` |
| Linux 容器 | 构建 `./cmd/tboxrclone` 后通过 `python3 scripts/ci/webdav_smoke.py /tmp/tboxrclone`，含 206、412、两次 400 及写失败后的内容核验 |
| macOS arm64 | 容器交叉编译，在本机原生运行 durablefile、localfile、journal、ownership、smh 和 finder-fixture 六个测试包，全部通过，未启用 race |
| Windows amd64 目标 | 在 Linux 设置 GOOS=windows、GOARCH=amd64，CLI 构建、逐包 go test -c、go vet ./... 通过。未运行 exe |
| Windows 原生 | 待验证。本机交叉编译不能执行 Windows 测试 |

## 整合 #24 后的原生验收

修复分支使用 workflow_dispatch 运行[单元测试](https://github.com/NytePlus/TboxRclone/actions/workflows/unit-tests.yml?query=branch%3Acodex%2Fissue-22-implementation)
和[集成测试](https://github.com/NytePlus/TboxRclone/actions/workflows/integration-tests.yml?query=branch%3Acodex%2Fissue-22-implementation)。
按 head_sha 配对两个工作流，逐项核对三个平台的竞态单测、vet、模拟契约、CLI、编译产物 HTTP、WebDAV/VFS 和 Rcat。
每个任务保留相应日志。#24 新增的 capabilityFS 与契约测试使用相同的测试目录清理逻辑，
仅 Go 测试二进制可以在测试结束时关闭该临时树下的实例锁。AboutCLI 子进程退出后由系统释放锁。

首轮 `5120e54` 的 [Windows 单测](https://github.com/NytePlus/TboxRclone/actions/runs/51729351068/job/159914494697)
通过锁、文件身份、权限和配额用例，但 TestDistinctUploadsReachDataPlaneTogether/new_parent 报 path busy。
同一目录的并发请求原本只共享逐级创建流程，另一请求的快速查询仍可能持有读锁。
现将同一空间、状态目录和路径的初始查询纳入共享流程，保留逐级创建和其他操作的独占检查。
新增 TestConcurrentEnsureSharesInitialLookup 核对等待者超时、原请求成功且只发一次查询。
本地 Linux 使用 race 连跑 10 次目录并发、查询次数、双上传重叠和单上传取消恢复用例，全部通过。
