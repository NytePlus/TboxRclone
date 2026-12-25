# #19 离线验收记录

基线 `2827631`，Go 1.26.0，固定 rclone `b93b73b`。5 个补丁重放后 17 个文件逐字节一致。发布流程复用 `bebf541`，保留 main 的三平台日常测试及新增断言。以下是本地测试结果，未创建标签或发布。

## 验收范围

- 在宿主机检查补丁，使用独立 Compose 项目 `tbox19onboard` 的 go-tests 镜像和预填的模块缓存，关闭 Go 模块代理。容器内无法解析外部工作树的 Git 路径，因此直接执行 `go test -race -skip '^TestLive' ./...` 和 `go vet ./...`，均通过。另通过源码行数检查及 3 个 Python 性能工具测试。
- TestOnboardingCLI 用模拟传输执行交互配置、about、自检失败、错误账号、轮换后错误空间、配置与输出泄漏检查、模拟 SJTU → 本地 crypt → 明文回读及 check --download。原 TestAboutCLI 继续覆盖显式 ID、token_file、状态目录和所有权目录。
- 使用 `bash scripts/ci/build-release.sh v0.0.0 .state/dist` 生成四个本地测试包。逐包校验 SHA-256、解压、检查架构，运行 tboxrclone version、help backends 和 tbox-state -help。macOS 与 Linux 均在 arm64 环境，amd64 使用兼容执行。未验证原生 Intel 硬件、签名、公证或线上下载。
- 以下命令中 BIN 是已解压的 tboxrclone 绝对路径。第一项使用内存 SFTP 和回环 S3 模拟服务，逐字节验证本地 → SFTP → S3 → 本地。第二项用固定上游模块编译仅含所需命令的 WebDAV 客户端，连接打包程序以临时目录提供的服务，验证 copy、check --download 和 copyto。未使用实际账户或挂载。

```sh
TBOX_BINARY="$BIN" go test -race -count=1 scripts/ci/testdata/remotes_test.go
(cd third_party/rclone && go build -o "$OLDPWD/.state/davclient" ../../scripts/ci/testdata/davclient.go)
python3 scripts/ci/webdav_smoke.py "$BIN" .state/davclient
```

## 体积与依赖

| 平台 | tar.gz 字节数 |
|---|---:|
| darwin-arm64 | 14,290,778 |
| darwin-amd64 | 15,769,182 |
| linux-arm64 | 13,963,128 |
| linux-amd64 | 15,606,127 |

可选原生注册单独提交于 `4c0b3bd`。go.mod 增加 42 个间接模块，主要为 AWS SDK、IBM SDK 与 SSH/SFTP 相关依赖，go.sum 增加 33 行。对照相同源码、打包内容和编译参数，仅将入口换回基线，darwin-arm64 CLI 从 19,039,506 增至 30,129,986 字节，压缩包从 11,202,996 增至 14,290,778 字节。归档时间等因素会影响复测。若仅保留 WebDAV 路径，需同步调整原生后端断言和 crypt 测试。

## 后续评估

1. 只对幂等读取评估 429、503 的有界退避，限制 Retry-After，覆盖等待取消与总时限，继续禁止自动重放写入和确认。
2. 对比 fshttp.NewClient 前先验证敏感查询串脱敏、重定向隔离与超时。用多页模拟和限流数据调整分页及 Pacer，签名允许时再透传 MIME。吞吐与超时归 #23。
3. JAAuthCookie 先明确最小权限、有效期与撤销方式。独立插件需对比固定上游版本的维护成本，继续重放和追踪补丁。sync、bisync 须独立验证删除边界、异常中断与恢复后再考虑开放。
