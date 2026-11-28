# FlClash MITM / HTTP/2 抓包实现记录

> 记录范围：2026-11-27 ~ 2026-11-28，分支 `feat/http-rewrite`。
> 最终状态：用户确认 HTTP/2 抓包已正常；gRPC 与 HTTP/1.1 分流稳定。

## 1. 结论

MITM 抓包链路已从零实现到可用，并覆盖 HTTP/1.1 与 HTTP/2（含 gRPC）。最终协议选择**不依赖域名列表或全局开关**，而是由客户端实际发起的 ClientHello 与上游真实协商结果共同决定：客户端 offered ALPN 先用于上游握手，上游协商出的协议再用于下游伪造证书的 ALPN，仅在客户端只支持 h2 时强制保持 h2。普通 HTTP/1.1 客户端不会被升级。

## 2. 背景与架构约束

- 前端已有完整 MITM 契约（9 个 `mitm.*` 方法、规则解析、CA 流程、exchange 展示），但公开内核 `core/method.go` 未注册任何 handler，`core/common_test.go` 还反向断言这些方法必须缺失。
- `rsFeature = false`。按仓库规则不能把开关改成 true，而是用 `tool/strip_rs_feature.dart` 移除检查（共剥离 27 个 Dart 文件）。
- Android 流量走 VPN TUN，不经过 HTTP 代理端口。拦截必须发生在入站 TCP 进入路由之前，即包装 `C.Tunnel` / `P.Tunnel` 接口，而不是另起一个 MITM 代理。
- `C.Tunnel` 是接口，但 `sing_tun.New` 内部会断言 `P.Tunnel`，包装器必须同时实现两者。

## 3. 实现阶段

| 阶段 | 内容 | 关键文件 |
|---|---|---|
| 契约层 | CA 生成/持久化/按 host 签发叶证书；9 类规则校验与执行；有界 capture store；9 个 handler 注册 | `core/mitm/ca.go`、`core/mitm/rules.go`、`core/mitm/store.go`、`core/mitm_methods.go` |
| 全端口拦截 | 内容嗅探（TLS ClientHello / HTTP method 前缀）而非按端口判断；包装 `HandleTCPConn`，委托 UDP/NatTable；配置重载 | `core/mitm_tunnel.go`、`core/mitm_config.go` |
| 协议保真 | SNI 嗅探、Host 头保真、utls Android 指纹伪装、压缩响应解码 | `core/mitm_tunnel.go` |
| HTTP/2 | `serveH2` + `MH.Http2Server.ServeConn`；上游 h2 `ClientConn` 复用；trailer 透传 | `core/mitm_tunnel.go`、`core/mitm/store.go` |
| 稳定性 | h2 连接生命周期解耦、失效重建、应用进程解析与图标显示 | `core/mitm_tunnel.go`、`lib/features/connection/http_requests.dart` |

## 4. 关键根因与修复

| 现象 | 根因 | 修复 |
|---|---|---|
| UI 打开「HTTPS 解密」不生效 | Dart 写 `enable`，Go 只读 `decrypt-tls` | Go 侧改为 `(enable \|\| decrypt-tls) && CA 已生成` |
| Android VPN 完全不走 MITM | `updateListeners` 在 Android 跳过 TUN，VPN 直接把 `tunnel.Tunnel` 交给 `sing_tun.New` | `core/tun/tun.go` 增加 `SetTunnel`；`handleStartTun` 注入 `mitmTunnelFor(tunnel.Tunnel)`；包装器补 `P.Tunnel` 委托 |
| 加了 bilibili 域名仍不解密 | TUN 入站 metadata 只有 fake-ip，mihomo 的域名嗅探在包装器之后才发生 | 在 `HandleTCPConn` 里先 `sniffSNI`，确认解密后才把 SNI 写回 metadata 并清掉 DstIP/DNSMode |
| bilibili 全部 412 | ① 回源把 Host 头写成 `host:443`，Bilibili 风控要求精确匹配；② Go 默认 TLS 指纹与请求头声明的 ignet 矛盾 | `outboundHost` 保留下游原始 Host；回源改用 `utls.HelloAndroid_11_OkHttp` |
| HAR body 是 base64 gzip 乱码 | 抓包保存的是压缩字节 | `decodeBody` 支持 gzip/deflate/br，解码后写回明文并移除 `Content-Encoding`，Store 透传 encoding 字段 |
| gRPC 显示 HTTP/1.1，`Grpc-Status: 2` | 下游 ALPN 只声明 `http/1.1`，客户端被强制降级 | 实现 `serveH2`，按协商协议分流 |
| h2 请求 `no Host in request URL` | h2 server 的 `r.URL` 只有 Path，authority 在 `r.Host` | `h2RoundTripFull` 补齐 `urlCopy.Host` 与 `Scheme` |
| 大量 HTTP/1.1 被升级成 HTTP/2 | 伪服务端无条件声明 `h2,http/1.1`，诱导客户端升级 | 撤销全局 h2 开关诱导；按客户端 offered ALPN 与上游协商结果决定（见第 5 节） |
| h2 抓包第一个 stream 后全失败 | `h2RoundTripOn` 每次 `defer cc.Close()`，关掉被复用的上游 h2 连接 | `upstreamSession` 缓存 `h2cc`，`sync.Mutex` 保护，`session.close()` 统一关闭 |
| gRPC 列表「开始有后面断」 | 三处：① 单 stream 失败返回 `closeAfter=true` 关闭整条下游连接；② 上游连接绑定首个请求的 `req.Context()`；③ cc 失效后不重建 | 失败返回 `false`；建连用 `context.Background()`；复用前检查 `h2cc.Err()` |
| 请求列表无应用图标 | strict 模式只有 PROCESS/UID 规则才解析进程；UI 只显示 method 标签 | Go 侧 `resolveProcess(md)` 主动解析；Dart 新增 `MitmAppWell` 显示 `OwnPackageIcon`，失败回退 |
| gRPC 仍顽固显示 h1 | `HelloAndroid_11_OkHttp` 的 ClientHello spec **没有 ALPN 扩展**，仅设置 `Config.NextProtos` 不会上 wire | 两阶段注入：先 `BuildHandshakeState()` 应用 preset，再 append `ALPNExtension` 并二次 `BuildHandshakeState()`，最后 `Handshake()` |

## 5. 最终协议判定逻辑（核心）

用户明确要求：**不能靠设置域名解决，必须按请求实际发起过程判断**。因此撤销了 `h2:` 域名标记与 `grpc.` 前缀方案，`core/mitm/rules.go` 回归纯域名解密。

`core/mitm_tunnel.go:decrypt` 的流程：

1. `tls.Config.GetConfigForClient` 从 ClientHello 拿到 `ClientHelloInfo.SupportedProtos`（客户端真实 offered ALPN）。
2. 用这组 ALPN 调 `openUpstream` 先与上游 utls 握手，取 `ConnectionState().NegotiatedProtocol`。
3. 若客户端**只** offered `h2`（gRPC 典型特征），即使上游探测降级也强制保持 h2，避免 gRPC 被降级成 `grpc-status 2`。
4. 用最终协议调 `authority.TLSConfig(host, proto)` 配置下游伪造证书，客户端协商到的协议即为最终协议。
5. 握手后直接读 `server.ConnectionState().NegotiatedProtocol` 分流 `serveH2` / `serve`，不再 peek `PRI`（空闲 gRPC 连接会被误判）。

`core/mitm/ca.go:Authority.TLSConfig(host, protocols...)` 为 variadic，默认 `["http/1.1"]`，只有显式传入才声明 h2。

关键测试：
- `TestGetConfigForClientReadsRealALPN`：覆盖 only-h2 / h2+h1 / only-h1 三种 offered。
- `TestOkHttpFingerprintNegotiatesH2OnlyWithInjectedALPN`：证明不注入 ALPN 时 OkHttp 指纹不会协商 h2，注入后才会。
- `TestH2RoundTripKeepsProtoAndTrailer`、`TestDecodeBodyHandlesContentEncodings`、`TestSniffSNIReadsHostBeforeRouting` 等。

## 6. 构建、安装与验证

- 构建命令：`dart tool/package.dart android --arch arm64`，产物在 `dist/`。
- 环境约束：工具链尽量走 Homebrew；rustup 由 brew 安装且需 `RUSTUP_TOOLCHAIN=1.99.0`；构建 shell 不加载 `~/.zshrc`，需显式带镜像与 JDK/SDK 环境变量；每次构建后 `git restore pubspec.lock`。
- 安装脚本：`tool/install_apk.sh`（或 `make install-apk`），自动选最新 arm64 APK 与 USB 设备，支持 `--device` / `--connect` / `--apk` / `--launch` / `--uninstall`。
- 验证策略：用户要求跳过 Go 全量测试套件，改用 `go build ./...`、Android 交叉编译、定向测试、注释密度门禁与真机实测。
- 真机结论：gRPC 与 h1 请求持续抓包无中断，gRPC 协议显示 HTTP/2.0、响应体 Protobuf 正确解析，应用图标正常显示。

## 7. 遗留事项与风险

- `jq` body rewrite、`map-local`、`request-body-mock` 仅校验不执行；请求级 JS 运行时返回 "not implemented"。
- `mitmScriptScope` 脚本授权未实现，属安全边界。
- Android 7+ 用户 CA 对 App 默认无效，系统信任链需 root/Magisk。
- `HelloAndroid_11_OkHttp` 只是对 ignet 指纹的近似，不是精确匹配。
- 部分阶段未跑 Go 全量测试（按用户要求跳过），仅做过构建与定向验证。
