# #19 离线验收记录

基线 `2827631`，Go 1.26.0，固定 rclone `b93b73b`。当前 6 个补丁重放后 19 个文件逐字节一致。WebDAV 专用保护、0007 上游回移和无补丁对照见[极端场景记录](remote-edges.md)。下方包体数据为 0007 之前的样包。发布流程复用 `bebf541`，保留 main 的三平台日常测试及新增断言。以下是本地测试结果，未创建标签或发布。

## 当前完整入口

`cmd/tboxrclone` 使用固定上游的 backend/all、cmd/all、lib/plugin 并额外注册 SJTU。在 darwin-arm64 预览包中，`help backends` 列出 70 个后端。注册范围依赖平台和编译标签，不能据此推断所有服务已通过实网验收。

- 四个平台都执行了 `bash scripts/ci/full-cli-smoke.sh "$BIN"`，检查代表性后端、命令和服务，验证本地 rcat → sync → cmp。发布工作流在解压 Linux amd64 包后执行同一检查，再跑 SFTP、S3 与 WebDAV 回环测试。
- 上游 selfupdate 默认写回当前程序，deb/rpm 安装会忽略输出路径。定制版拦截这两条路径，允许检查上游版本和另存到新文件。两个别名均通过拒绝测试，检查路径用完整版本号避免联网。另验证 noselfupdate 构建。没有下载或安装上游程序。
- 预览包使用 CGO_ENABLED=0。用空白插件文件验证上游加载器报告不支持且 CLI 能继续运行。没有加载第三方插件或验证动态插件 ABI。
- 模拟 SJTU 下逐条检查 deletefile 和 sync 默认拒绝删除，普通删除权限无法启用 purge，显式启用整目录回收仍禁止回收写根。断言要求具体拒绝原因且不得发出变更请求。未授权真实账户写入，未对 bisync、跨后端 move 或任意包装后端组合做恢复保证。
- 相对 `4457722`，go.mod 新增 154 个模块，已有 Cobra 转为直接依赖，go.sum 增加 249 行、移除 4 行。darwin-arm64 的 CLI 从 30,129,986 增至 80,929,378 字节。以下为 `bash scripts/ci/build-release.sh v0.0.1 .state/full-verified` 的本地样包，均校验 SHA-256 并解压运行两个程序。amd64 通过兼容执行验证。

| 平台 | 完整版 tar.gz 字节数 |
|---|---:|
| darwin-arm64 | 31,347,148 |
| darwin-amd64 | 34,090,365 |
| linux-arm64 | 30,220,334 |
| linux-amd64 | 33,550,768 |

## 离线测试方法与原始基线

- 在宿主机检查补丁，使用独立 Compose 项目 `tbox19onboard` 的 go-tests 镜像和预填的模块缓存，关闭 Go 模块代理。容器内无法解析外部工作树的 Git 路径，因此直接执行 `go test -race -skip '^TestLive' ./...` 和 `go vet ./...`，均通过。另通过源码行数检查及 3 个 Python 性能工具测试。
- TestOnboardingCLI 用模拟传输执行交互配置、about、自检失败、错误账号、轮换后错误空间、配置与输出泄漏检查、模拟 SJTU → 本地 crypt → 明文回读及 check --download。原 TestAboutCLI 继续覆盖显式 ID、token_file、状态目录和所有权目录。
- 使用 `bash scripts/ci/build-release.sh v0.0.0 .state/dist` 生成四个本地测试包。逐包校验 SHA-256、解压、检查架构，运行 tboxrclone version、help backends 和 tbox-state -help。macOS 与 Linux 均在 arm64 环境，amd64 使用兼容执行。未验证原生 Intel 硬件、签名、公证或线上下载。
- 以下命令中 BIN 是已解压的 tboxrclone 绝对路径。第一项使用内存 SFTP 和回环 S3 模拟服务，逐字节验证本地 → SFTP → S3 → 本地。第二项用固定上游模块编译仅含所需命令的 WebDAV 客户端，连接打包程序以临时目录提供的服务，验证 copy、check --download 和 copyto。未使用实际账户或挂载。

```sh
TBOX_BINARY="$BIN" go test -race -count=1 scripts/ci/testdata/remotes_test.go
(cd third_party/rclone && go build -o "$OLDPWD/.state/davclient" ../../scripts/ci/testdata/davclient.go)
python3 scripts/ci/webdav_smoke.py "$BIN" .state/davclient
```

## 历史对照 · 精简入口 `4457722`

| 平台 | tar.gz 字节数 |
|---|---:|
| darwin-arm64 | 14,290,778 |
| darwin-amd64 | 15,769,182 |
| linux-arm64 | 13,963,128 |
| linux-amd64 | 15,606,127 |

可选原生注册单独提交于 `4c0b3bd`。go.mod 增加 42 个间接模块，主要为 AWS SDK、IBM SDK 与 SSH/SFTP 相关依赖，go.sum 增加 33 行。对照相同源码、打包内容和编译参数，仅将入口换回基线，darwin-arm64 CLI 从 19,039,506 增至 30,129,986 字节，压缩包从 11,202,996 增至 14,290,778 字节。归档时间等因素会影响复测。

## 后续评估

1. 只对幂等读取评估 429、503 的有界退避，限制 Retry-After，覆盖等待取消与总时限，继续禁止自动重放写入和确认。
2. 对比 fshttp.NewClient 前先验证敏感查询串脱敏、重定向隔离与超时。用多页模拟和限流数据调整分页及 Pacer，签名允许时再透传 MIME。吞吐与超时归 #23。
3. JAAuthCookie 先明确最小权限、有效期与撤销方式。独立插件需对比固定上游版本的维护成本，继续重放和追踪补丁。sync、bisync 已随完整入口注册，推荐用于 SJTU 生产数据前仍须独立验证删除边界、异常中断与恢复。
