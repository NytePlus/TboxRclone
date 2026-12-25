# Windows 文件系统适配与验证（#22）

基线为 `origin/main 4133cff`，rclone 子模块固定在 `b93b73bc`，已执行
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
  对直接创建和删除文件的调用，SyncDir 在同目录写入、刷新、写穿重命名并清理一个临时文件。
  这只能检查该次写穿操作，不能证明其他目录项已落盘或达到 Unix 目录 fsync 的断电保障。
  发布后发生错误仍按结果不确定处理。未做断电、网络卷或其他文件系统验证。
- Finder 样本在 Windows 上用全角双引号和问号，保留全部 13 个文件。仅 Unix 运行文件系统 FIFO 子例。
  链接、同内容同时间戳替换、打开后替换、进程退出、并发预留与并发发布均保留测试。

## 本次验证

使用独立 Compose 项目 `tboxissue22ffbe` 和仓库固定的 Go 1.26.0 镜像。
宿主机已先检查补丁。测试只用本地模拟服务和回环地址。

| 环境 | 结果 |
| --- | --- |
| Linux 容器 | 通过 `go test -race -count=1 -timeout=12m -skip '^Test(Live.*\|BackendContract)$' ./...` 和 `go vet ./...` |
| Linux 容器 | 单独通过 `go test -race -count=1 -timeout=12m -run '^TestBackendContract$' ./backend/sjtu/test` |
| Linux 容器 | 构建 `./cmd/tboxrclone` 后通过 `python3 scripts/ci/webdav_smoke.py /tmp/tboxrclone`，含 206、412、两次 400 及写失败后的内容核验 |
| macOS arm64 | 容器交叉编译，在本机原生运行 durablefile、localfile、journal、ownership、smh 和 finder-fixture 六个测试包，全部通过，未启用 race |
| Windows amd64 目标 | 在 Linux 设置 GOOS=windows、GOARCH=amd64，CLI 构建、逐包 go test -c、go vet ./... 通过。未运行 exe |
| Windows 原生 | 待验证。当前没有 Windows 执行环境，未推送或触发远程 CI |

Windows 原生验收沿用 unit-tests.yml 和 integration-tests.yml 的 windows-latest 任务。
需确认竞态单测、静态分析、模拟服务契约、实际编译的 exe 回环 HTTP、上游 WebDAV、VFS 和 Rcat
全部通过，尤其核对 Windows ACL、锁替换拒绝、崩溃后配额及发布失败用例。
