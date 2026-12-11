# HTTP Rewrite 调研与设计

> 状态：设计稿，仅覆盖调研、方案与实现约束；本文不代表功能已经实现，也不包含编码。
>
> 目标平台：当前 Android-only 分支。执行位置在 Go Core 的 HTTPS MITM 链路内，不依赖 Flutter 页面或 Dart isolate 存活。

## 1. 执行摘要

### 1.1 已确认的边界

1. **只以 Surge 为脚本语法、Rewrite 和宿主 API 的设计基准。** Quantumult X（下文简称 QX）与 Loon 仅保留调研对比，不作为解析或运行兼容目标，不建设多方言适配层。
2. 脚本范围包括 HTTP request/response、cron、event、generic，并统一提供受限的 `$httpClient`、`$persistentStore`、`$notification.post` 和 `setTimeout`；不实现 QX 的 `$task.fetch`、`$prefs`、`$notify` 或 Loon 专有形式。
3. cron 和 event **只在 Core 运行期间触发**。Core/VPN 停止后取消调度，不引入 Android 后台唤醒、开机补跑或应用未运行时执行。
4. 持久化是**所有已授权脚本共享的全局键值空间**，不按模块或脚本隔离。任一脚本都能读写或删除其已知相同键，因此可能影响其他脚本。
5. HTTP Script/JQ/Body 失败采用 fail-open：不提交失败动作的修改，记录原因并继续转发。cron、event、generic 没有可放行的原始 HTTP 内容，失败只结束本次会话并记录。
6. cgo 可以使用。因此 JS 引擎选型不再以“纯 Go”为硬约束，但仍须控制 Android NDK、gomobile、原生内存安全和维护成本。
7. rule、dns、Information Panel、Shortcuts、外部 HTTP API 和 Surge 的 iOS `wake-system` 不因本次扩展自动纳入；已有解析入口可以保留，但必须作为未支持项诊断。

### 1.2 推荐结论

- **JS 引擎：优先 QuickJS-NG 固定版本，通过项目内窄 cgo 适配层接入 Go Core。** Sobek 是纯 Go 备选；现有 `flutter_js` 不复用于请求热路径，并在 profile 转换迁移通过第 12 节的门禁后移除。
- **统一异步会话：每次脚本运行都有独立 Runtime/Context/Session。** 固定 owner 串行执行源码、Promise job、timer 和网络回调；所有工作共享一个总 deadline，结束时取消子请求和 timer。
- **JQ 引擎：gojq。** 配置加载时编译，执行时使用 `RunWithContext`；只有恰好一个合法 JSON 输出才替换 Body。
- **规则模型：结构化、不可变的 Surge 子集快照。** Dart 只解析本文接受的 Surge 规则形式，Go 热路径不再拆字符串，也不重复解析模块文本；其他软件语法显式报告为不支持。
- **执行顺序：Request Header → URL/终止动作 → Request Body → Request Script → 回源 → Response Header → Response Body/JQ → Response Script → 写回。**
- **冲突模型：修改类规则按全局顺序执行，URL 替换采用第一条有效规则，终止动作短路，每个 request/response 阶段最多执行第一条完整命中的 Script。**
- **Body 模型：无 Body 动作时保持流式；需要修改时才完整缓冲。** 超限时拼接原始前缀和剩余流，绝不能把截断或解压后的前缀当成原 Body 回写。
- **`reject-200`：作为 FlClash 自有扩展，明确映射为“本地合成 HTTP 200＋空 Body”。** 它不是 Surge 原有语法，也不是断连或把上游响应状态改成 200。
- **脚本网络：一个 Go HTTP Executor，只提供 Surge 风格 `$httpClient` callback。** 子请求绕过 Rewrite/Script，防止递归；不额外提供 `$task.fetch` Promise 外观。
- **调度与事件：Core 级 Scheduler/Event/Session 管理器。** cron 使用设备本地时区；network-changed 接现有网络重置入口；generic 只能手动运行已授权脚本。
- **持久化与通知：Go 全局 ScriptStore＋Android 原生通知回调。** 存储串行写并原子替换；通知不经过 Flutter event 通道，也不复用 VPN 前台服务通知。

## 2. 项目现状与主要缺口

### 2.1 现有扩展点

主要执行点是 `core/mitm_tunnel.go` 的 `mitmTunnel.roundTrip`：

1. 在回源前执行 URL Rewrite；reject 和 redirect 可以本地生成响应。
2. 当前请求和响应 Body 都通过 `io.ReadAll(io.LimitReader(..., mitmBodyLimit))` 读取，`mitmBodyLimit` 为 1 MiB。
3. 当前支持 gzip、deflate、br 解码；Body 改写后移除 `Content-Encoding` 并重算 `Content-Length`。
4. HTTP/2 路径还会提前读取一次响应 Body。流式化时必须同时修改该路径，不能只改 `roundTrip`。
5. 当前所有 reject 都合成 HTTP 200。这只是项目现状，不是 QX、Loon、Surge 的共同语义。

### 2.2 规则与脚本缺口

- `core/mitm/rules.go` 仍使用多组字符串列表，缺少模块、阶段、原始序号和结构化参数。
- URL Rewrite 返回的 target 尚未完整应用到上游请求，URL 替换链路不完整。
- 所谓 response regex 当前实际使用 `strings.ReplaceAll`，没有执行正则。
- Request Body Rewrite、JQ、map-local、request-body-mock 和请求级 JS 尚未执行。
- `core/mitm_methods.go` 的 `handleMitmRunScript` 固定返回未实现。
- `lib/common/mitm_module.dart` 已有较大的 Surge/Loon/QX/Stash 解析器，`lib/common/loon_rewrite.dart` 也支持 Loon 新版解析；这些是当前项目现状，不再意味着本方案需要保留其运行语义。
- 后续可执行快照只接受本文定义的 Surge 子集。已有其他格式解析代码无需在本任务中清理，但其结果不得进入新的脚本执行器，也不能在 UI 中显示为兼容支持。
- 现有解析器已经识别 http-request/http-response/cron/event/generic，但解析结果尚不等于 Core 已能调度或执行。
- 当前 `_scriptEvents` 只有 network-changed、engine-started、profile-reloaded，需要增加 notification；rule/dns 虽能被识别，但不在本次执行范围内。
- `core/mitm_methods.go` 已暴露手动运行入口，`mitmTaskName` 也已能为 cron/event/generic 生成任务名；实现时必须把入口约束为运行快照内已授权的 script ID/name，而不是接受任意源码。

### 2.3 调度、原生回调与生命周期现状

- `core/connection.go` 的 Android 网络重置最终进入 `handleNetworkChanged()`，可在这里向 Core 事件调度器投递 network-changed，但必须去抖，不能把一次系统回调直接等同于一次脚本执行。
- `core/timezone/timezone_android.go` 已通过 Android 系统属性初始化 `time.Local`，cron 应复用该时区，不另建 Dart 时区状态。
- `core/lib.go` 的 `SetEventListener` 会在 Flutter detach 时被清空；它适合 UI 事件，不适合作为脚本通知的唯一投递路径。
- Android `NotificationModule` 当前只负责低优先级、持续的前台服务通知。脚本通知必须使用独立 channel 和通知 ID，不能覆盖 VPN 状态通知。
- `core/mobile` 的 gomobile 回调接口方法都必须返回 `error`，让 Java 异常被清出并交回 Go；否则 pending JNI exception 可能在下一次调用时使进程中止。
- Core 停止必须由统一生命周期所有者取消 cron、event 队列、运行中 Session、子请求和待发送通知；不能让这些组件各自监听 Flutter 状态。

### 2.4 为什么不能复用现有 Flutter JS 链路

`lib/common/javascript.dart` 使用 `flutter_js`/QuickJS 执行同步 `main(config)`，每次创建 Runtime，并在 Android 上设置 10 秒超时和 256 MiB 内存限制。它适合 profile 转换，但不适合请求级 Rewrite：

- 依赖 Dart/Flutter 调用链，而 Android VPN/Core 在 Flutter detach 后仍须处理流量。
- 每次跨层传输请求、响应和 Body 会产生额外复制、线程调度和生命周期问题。
- profile 转换的超时和内存值不能直接作为高并发请求热路径的参数。

可以复用的是 QuickJS 集成经验和兼容测试样本，不是这条执行链路。profile 转换也应在 Core 引擎通过兼容门禁后迁出该链路，最终删除 `flutter_js`；迁移完成前仍保留现有实现作为回退。

## 3. 三款 iOS 软件的能力与差异

以下整理本次相关的 HTTP Rewrite、cron、event、generic、脚本网络、持久化和通知能力。**对比只用于说明选型依据；后续实现只参考 Surge。** QX/Loon 的时间单位、默认值、返回类型和规则形式不进入 FlClash 适配层。

### 3.1 对比总表

| 维度 | Quantumult X | Loon | Surge |
| --- | --- | --- | --- |
| 规则组织 | URL、Header、Body、JQ、echo-response、Script 统一出现在 rewrite 规则中 | 旧版按 Rewrite/Script 类型声明；新版使用条件与 Action 管道 | URL、Header、Body Rewrite 与 Script 分区，阶段顺序明确 |
| 条件 | 以 URL 正则为主，不同规则类型决定阶段 | 新版支持 URL、方法、请求/响应 Header、状态码及 AND/OR | 主要以完整 URL 正则匹配，Script 通过类型区分阶段 |
| 非 Script 修改 | URL、Header、Body、JQ 和本地响应 | URL、Header、Body、JSON/JQ、Mock、Redirect | URL、Header、Body、JQ、Redirect |
| Script 选择 | 按具体 script 规则类型匹配 | 新版每个 request/response 阶段最多第一条完整命中 | 每个 request/response 阶段最多第一条命中，按 profile 顺序 |
| Body 与 Script | 由 `script-request-header/body`、`script-response-header/body` 等类型区分 | 新版 Request Body Rewrite/Mock 命中时 Request Script 不执行；Response Body Rewrite 命中时 Response Script 不执行 | Body Rewrite 先于 Script，Script 能看到已改写 Body |
| 请求阶段直接响应 | `script-echo-response` 等类型支持 | Request Script 可 `$done({response: ...})` | Request Script 可 `$done({response: ...})` |
| 普通 reject | 官方当前样本定义为 404 空内容，并带短时重复请求的动态延迟机制 | 旧版为直接断连；新版 `reject(status[, body])` 可指定状态与文本 | URL Rewrite 支持 reject；官方 URL Rewrite 文档未把它定义为 200 空响应 |
| reject-200 | 200 空内容 | 旧版为 200 空 Body；新版用 `reject(200)` 等表达 | URL Rewrite 文档没有 `reject-200` 类型 |
| `$done()` 差异 | 返回形态随 Header、Body、echo 等规则类型变化 | 旧版裸 `$done()` 表示中断，`$done({})` 才是不修改 | HTTP Script 中 `$done()` 和 `$done({})` 均表示不修改 |
| 状态码形态 | 历史官方样例可出现 `"HTTP/1.1 200 OK"` 状态行 | 新版使用数字状态码 | 使用数字状态码 |
| 默认超时 | 官方 `$task.fetch` 样例默认 HTTP timeout 为 10 秒；不据此推定 FlClash 总会话默认值 | 新版 HTTP Script 默认 20 秒、非 HTTP 默认 300 秒；`$httpClient` 文档中的默认请求 timeout 为 5000 毫秒 | HTTP Script 文档默认 5 秒；`$httpClient` 的 timeout 以秒为单位，均包含平台特定背景 |
| cron | `[task_local]` 支持 5 字段和前导秒的 6 字段表达式 | 旧版独立 cron；新版 `cron <expr> then script(...)` | 支持 5 字段和前导秒的 6 字段；输入 `$cronexp`，结果忽略 |
| event | `event-network`、`event-interaction`；官方说明 event 任务依赖 Tunnel 运行 | 旧版和新版都有 network-changed，但多条规则的选择语义不同 | network-changed、notification、engine-started、profile-reloaded；输入 `$event` |
| generic | `event-interaction` 可映射为手动任务，但不复制 QX 特有 UIAction | 旧版 generic；新版 `generic then script(...)`，可返回 `{title,content}` | generic 由手动或外部入口触发；普通手动运行结果忽略，Panel 才消费展示字段 |
| 脚本网络 | `$task.fetch(request)` 返回 Promise；响应为 statusCode、headers、文本 body | `$httpClient` 使用 callback；支持二进制、策略和多种 TLS/重定向选项 | `$httpClient` 使用 callback；支持方法、二进制、重定向、Cookie 和策略等选项 |
| 持久化 | `$prefs`，显式 key，支持全量删除 | `$persistentStore`；省略 key 时按 `$script.name`；`remove()` 清空全部 | `$persistentStore`；省略 key 时按 script-path；字符串存储，非字符串可 JSON 序列化 |
| 通知 | `$notify(title, subtitle, message)` | `$notification.post` 支持附件和延迟等参数 | `$notification.post` 支持基础文本和 options；notification event 中禁止再次 post |

### 3.2 Surge：唯一设计基准

- 管线顺序为 Header Rewrite → URL Rewrite → Body Rewrite → Script。
- URL Rewrite 对完整 URL 正则匹配，支持透明改写、302/307 和 reject；`header` 模式多条命中只执行第一条。
- Header/Body 多条规则可顺序执行；每个 request/response 阶段最多一条 Script。
- `$done()` 或 `$done({})` 不修改；重复调用被忽略；未调用最终超时。
- Request Script 可修改 URL、Headers、Body，也可直接返回合成响应；`abort: true` 表示关闭连接。
- `requires-body` 决定是否等待完整 Body，`binary-body-mode` 使用 `Uint8Array`。
- JQ 输入必须是合法 JSON；empty output 保留原 Body；无效表达式告警并跳过。
- 响应超限可跳过修改并继续原样流式转发；请求超限、chunked request 和 `Expect: 100-continue` 有额外限制。

**FlClash 不照搬之处：**统一采用已确认的 fail-open；不把 Surge 的平台超时和并发限制当作 Android 目标；不引入 Surge 没有的 `reject-200` 语义。

### 3.3 Loon：仅调研对照

旧版 reject 系列语义清晰：

| Loon 旧版动作 | 官方语义 |
| --- | --- |
| `reject` | 直接断开连接 |
| `reject-200` | HTTP 200＋空 Body |
| `reject-img` | HTTP 200＋1×1 图片 |
| `reject-dict` | HTTP 200＋`{}` |
| `reject-array` | HTTP 200＋`[]` |

新版语法为：

```text
<phase> if <condition> then <action> [| <action> ...]
```

- Action 从左到右执行，同一阶段所有匹配 Rewrite 按配置顺序执行。
- 本地配置优先于插件；某 Action 失败时保留此前修改并继续后续 Action。
- 新版 `reject(status[, body])` 可指定 100…599 和 UTF-8 文本；`reject_dict(status)` 等也可指定状态码。
- 新版 Script 每阶段最多第一条完整命中；Body Rewrite/Mock 与对应阶段 Script 存在互斥规则。

上述内容只用于说明 Loon 与 Surge 的差异。FlClash 不解析或执行这些 Loon 形式，也不保留裸 `$done()` abort、Action 管道或 Loon reject 映射。

### 3.4 QX：仅调研对照

- 统一规则模型便于把 URL、Header、Body、JQ 和 Script 视为同一管线的不同动作。
- `reject`、`reject-200`、图片和 JSON 空响应均有明确区分。
- `$done` 可按规则类型返回对象、Body 字符串或完整响应。
- 官方当前样本包含 `$prefs`、`setTimeout`、`$task.fetch`、`$notify`；`$task.fetch` 的 Promise 响应携带 statusCode、headers 和文本 Body，失败 reason 可携带 error。
- QX 的 event 任务只有 Tunnel 运行时才能触发，与本文已经确认的 Core-only 边界相近，但不据此引入 QX 的其他 UI 或后台语义。

上述内容只用于说明 QX 与 Surge 的差异。FlClash 不实现 QX 的 `$task.fetch`、`$prefs`、`$notify`、状态行结果、event-interaction 或 reject 系列映射。

### 3.5 非 HTTP 能力差异与选型结论

1. **cron：**三方都有 5/6 字段形式。本文只接受 Surge 风格配置与 `$cronexp`，不采用 Surge 的 iOS `wake-system`，也不引入 Loon 的 300 秒默认预算。
2. **event：**Surge 支持四类事件并输入 `$event.name/data`，notification event 内禁止再次 `$notification.post`。Loon 新旧版对 network-changed 的规则数量不同，QX 使用 event-network/event-interaction；这些差异仅作调研记录，FlClash 只实现 Surge 事件名和选择语义。
3. **generic：**Loon 可返回 `{title,content}`，Surge 普通手动运行忽略结果而 Panel 消费展示字段。FlClash 采用 Surge generic 入口，并将 `{title,content}` 作为手动运行的 FlClash 返回扩展，不引入 Panel、Shortcuts 或外部 HTTP API。
4. **脚本网络：**Surge/Loon 使用 callback，QX 使用 Promise。FlClash 只提供 Surge 风格 `$httpClient`，timeout 单位为秒，不实现其他两套外观和单位转换。
5. **时间表示：**FlClash 只采用 Surge 的 `$script.startTime` UNIX 秒数，不生成 Loon 的 Date 形式。
6. **参数：**FlClash 的 `$argument` 只接受 Surge 规则传入的字符串，不实现 Loon 新版的 null/Object 参数模型。
7. **存储：**只提供 Surge `$persistentStore`，省略 key 时按 script-path 形成默认键；全局共享是 FlClash 已确认的存储边界，不实现 QX/Loon API。
8. **定时器：**只提供受限 setTimeout/clearTimeout；不实现 Loon setInterval 的历史行为，也不提供其他循环定时器。

## 4. JS 引擎方案对比与选型

### 4.1 方案对比

| 方案 | 优势 | 主要代价或限制 | 结论 |
| --- | --- | --- | --- |
| QuickJS-NG＋窄 cgo 层 | 现代 ECMAScript；启动开销低；TypedArray；原生提供 Runtime 内存、栈和执行中断接口；适合短生命周期脚本 | 引入 C/NDK、引用计数和线程亲和成本；原生缺陷可能影响整个 App；需自行审计 Go 绑定 | **推荐，先过验证门禁** |
| 官方 QuickJS＋窄 cgo 层 | 官方当前版本支持大部分 ES2025；同样的内存/栈/中断接口；源码规模小 | 与 NG 的工程、发布和社区结构不同；仍有全部 cgo 成本 | QuickJS-NG 验证不通过时的同族备选 |
| Sobek | 纯 Go；Grafana 维护；`Program` 可编译后并发执行；`Interrupt` 易接入；无 C 内存破坏面 | 完整 ES5.1＋多数 ES6，ESM 实验性；没有等价于 QuickJS 的任意 JS Heap 硬上限；现代语法兼容性较弱 | **纯 Go 备选** |
| goja | 纯 Go、成熟、嵌入容易 | 与 Sobek 类似，且现代 JS 与资源限制不优于推荐方案 | 不优先 |
| `buke/quickjs-go` | 已封装 QuickJS-NG、TypedArray、超时和内存接口 | 项目 README 明确写明尚未达到生产可用、API 可能变化；默认 Context 还可能注入 std/os/timers | 不直接作为生产依赖；可参考其边界设计 |
| Flutter QuickJS / `flutter_js` | 项目已有经验，Android 已运行 | 依赖 Flutter/Dart，不能满足 VPN 后台独立执行；与 Core 引擎并存会增加维护面 | profile 迁移门禁未通过时保留；通过后移除 |
| Android JavaScriptEngine / V8 | 现代 JS、平台能力 | API 级别、独立进程/IPC、生命周期和包体成本；请求热路径复杂 | 不推荐 |

### 4.2 选择 QuickJS-NG 的依据

1. **现代 JavaScript 支持是首要收益。** 即使只参考 Surge，目标脚本仍可能使用现代 ECMAScript、Promise 和 TypedArray；QuickJS-NG 比只覆盖 ES5.1/部分 ES6 更稳妥。
2. **资源控制接口更完整。** `JS_SetInterruptHandler` 用于执行中断，`JS_SetMemoryLimit` 限制 Runtime 分配，`JS_SetMaxStackSize` 限制栈。
3. **短调用适配性好。** QuickJS 面向嵌入，Runtime 启动成本低，不依赖 JIT。
4. **二进制 Body 有自然表示。** 文本模式使用 JS String，二进制模式使用 `Uint8Array`。
5. **cgo 已被允许。** 不再需要用纯 Go 牺牲语法覆盖和资源控制。

这不是对第三方基准的采用。所有性能结论必须以 FlClash 的真实脚本、真实 Body 大小和 Android 真机测量为准。

### 4.3 接入方式

建议在独立包中实现窄接口，业务管线只依赖 Go 抽象，不直接暴露 C 类型：

```text
Prepare(source, metadata) -> immutable ScriptProgram/source snapshot
Start(snapshot, ScriptContext, deadline, limits) -> Session
Session.events <- TimerFired | HTTPCompleted | Cancelled
Session.result -> ScriptResult | ScriptError
```

适配层只包装所需 C API：Runtime/Context 创建与销毁、源码求值、pending job 执行、普通值与 TypedArray 转换、Promise 状态、宿主函数、异常、执行中断、内存和栈限制。业务管线只依赖 Go 抽象，不直接暴露 C 类型。

约束：

- 每次运行使用独立 Runtime＋Context＋Session，不在请求或任务间共享 JS 对象或全局状态。
- 同一 Runtime 由固定 owner goroutine 串行访问；需要时锁定 OS thread，销毁也在同一 owner 上完成。Go 网络回调、Scheduler 和 Android 回调不得直接触碰 QuickJS，只能向 Session 的有界事件队列投递。
- owner 依次执行顶层源码、QuickJS pending jobs、timer 和网络完成事件，直到 `$done`、异常、超时或取消。Promise resolve/reject 和必要的 async/await 链由 pending job 驱动，不需要 ES module 或顶层 await。
- `$done` 或取消后不再接受迟到回调；销毁前取消所有子请求和 timer，释放 callback/Promise 关联的 JSValue。
- 中断回调用于停止 JS 执行，不能当作停止任意阻塞 C/Go 宿主调用的保证。网络通过异步 Executor 避免阻塞 owner；同步存储写等少数宿主 I/O 必须单独说明硬超时限制。
- 所有 `JSValue`、Context、Runtime 都有明确释放路径；超时、异常、事件队列已满和 Go panic 路径同样释放。
- 不加载 `std`、`os`、原生模块、Worker 或引擎默认 timers；使用 bare context，只注册本文定义的受限 timer、网络、存储和通知 API。
- 初期缓存不可变源码和内容哈希，不持久化 QuickJS 字节码。字节码与引擎版本绑定，官方也未把它作为不受信任数据的安全交换格式。
- QuickJS 内存上限只覆盖 JS Runtime，不覆盖 Go 中的原始 Body、子请求、解码副本、事件队列、存储快照、结果副本和日志，必须另外限制。
- 引擎版本必须固定并记录校验信息；升级时重跑兼容、异步取消、泄漏、崩溃和 Android ABI 测试。

若 Android 验证不能达到门禁，回退到 Sobek，而不是去掉超时或内存限制。

## 5. JS 脚本格式、生命周期与 API

### 5.1 脚本格式与入口

采用**顶层脚本＋受限异步任务**，与目标软件的主要使用方式一致；不要求 `main()`，也不复用 profile 转换格式。

```javascript
const body = JSON.parse($response.body);
body.rewritten = true;
$done({body: JSON.stringify(body)});
```

```javascript
$httpClient.get({url: 'https://example.com/config.json'}, (error, response, data) => {
  if (error) {
    console.log(String(error));
    $done({});
    return;
  }
  $done({title: 'Fetched', content: data});
});
```

配置只接受本文定义的 Surge 子集，由规则声明 URL、阶段、cron/event/generic 类型、`requires-body`、`binary-body-mode`、超时等；JS 文件自身不声明匹配规则。`$argument` 是规则传入的字符串，不由 Core 猜测为 JSON，也不实现其他软件的参数类型。

引擎可执行 Promise、`.then/.catch/.finally`、Promise job 和普通 async function/IIFE 链，但宿主网络只提供 `$httpClient` callback；脚本可以自行包装 Promise，不另提供 `$task.fetch`。**不支持顶层 await、ES module 加载或动态 import**。脚本是否完成只由 `$done` 决定，顶层最后一个表达式恰好是 Promise 不等于完成。除本文明确开放的 timer、网络、存储和通知外，不开放文件、环境变量、进程、Worker 或原生模块。

### 5.2 生命周期

1. **模块加载：**只解析接受的 Surge 子集，记录模块、规则序号、脚本内容哈希和资源 ID；其他格式形成不支持诊断。
2. **授权：**脚本声明或哈希变化时沿用模块授权门槛；未获授权不得进入可执行快照。授权文案必须明确全局存储可跨脚本读写/删除、脚本可发起网络请求和发送通知。
3. **编译快照：**校验规则、正则、JQ、脚本源码及参数，生成不可变配置；不支持项形成逐条诊断。
4. **Core 就绪：**发布快照后安装 cron schedule 和 event 订阅，并触发一次 engine-started。Core 未运行时 generic 返回不可用，cron/event 不触发。
5. **请求或任务开始：**HTTP Exchange、 cron、event 或手动 generic 获取一次快照引用；本次运行不随后续热更新改变。
6. **规则匹配：**HTTP 先以 URL/Header/状态等廉价条件筛选，只有需要 Body 的规则才触发 Body 缓冲；非 HTTP 由 CronSpec、事件名或已授权 script ID/name 选择。
7. **Session 执行：**创建独立 Runtime/Context/Session，注入对应上下文和宿主 API，设置总 deadline、内存、栈、请求数、timer 数和并发限制。
8. **结果校验：**HTTP 必须恰好一次 `$done` 并通过 schema 后一次性提交；cron/event 的结果忽略但仍须 `$done`；generic 可把 `$done({title,content})` 返回给手动调用方。
9. **销毁与记录：**取消子请求和 timer，拒绝迟到事件，释放 Runtime，记录触发类型、耗时、结果或跳过原因。执行期间不持有全局配置锁。

热更新以原子方式替换快照；在途 Exchange/Session 继续使用旧快照，旧快照在最后一个引用结束后释放。配置更新先取消旧 cron schedule 和 event 订阅，再安装新快照；撤销授权或 Core 停止则取消相关在途 Session。时区变化在当前 Core 进程内不保证动态刷新，沿用项目现有 `time.Local` 初始化边界。

### 5.3 上下文对象

#### 所有脚本的公共上下文

| 名称 | 类型 | 语义 |
| --- | --- | --- |
| `$script` | object | 只读 Surge 风格元数据，含已授权的 name/path/type 和本次运行信息 |
| `$script.startTime` | number | 本次运行的 UNIX 秒数 |
| `$argument` | string | Surge 规则传入的参数；缺省时为空字符串，不自动猜测 JSON |
| `$trigger` | string | 实际触发类型：http-request、http-response、cron、event、generic 或 manual；原始脚本类型由 `$script.type` 保留 |
| `$cronexp` | string，可选 | 仅 cron；归一化前的本次 Cron 表达式 |
| `$event` | object，可选 | 仅 event；含 name 和有界结构化 data |
| `$environment.params` | object，可选 | 仅承载调用方显式提供的安全参数，不暴露系统环境变量或任意设备信息 |

`$script` 中的标识必须来自不可变快照，而不是脚本运行时自行改名；持久化省略 key 时使用 script-path 形成默认键。`$event.data` 对 notification 可含 title/subtitle/body/identifier；对 network-changed 只提供 Core 已确认的结构化元数据，不伪造 Surge 特有的其他网络字段。

#### Request 阶段

| 名称 | 类型 | 语义 |
| --- | --- | --- |
| `$request.url` | string | 进入脚本时的当前 URL |
| `$request.method` | string | 当前 HTTP 方法 |
| `$request.headers` | object 或 Surge Header 数组 | 当前请求 Header 快照 |
| `$request.body` | string 或 Uint8Array，可选 | 文本模式为合法 UTF-8 字符串；`binary-body-mode=true` 时为 Uint8Array |
| `$response` | 不存在 | 请求尚未回源 |

#### Response 阶段

| 名称 | 类型 | 语义 |
| --- | --- | --- |
| `$request` | object | 已应用请求 Rewrite 后的请求快照 |
| `$response.status` | number | 内部归一化状态码 |
| `$response.headers` | object 或 Surge Header 数组 | 当前响应 Header 快照 |
| `$response.body` | string 或 Uint8Array，可选 | 文本模式为合法 UTF-8 字符串；二进制模式为 Uint8Array |

`requires-body=false` 时不为 Script 预读 Body，相应字段缺省。`requires-body=true` 才保证在限制内尝试读取；读取失败或超限不会向脚本提供伪造的截断 Body。cron/event/generic 不注入伪造的 `$request` 或 `$response`。

普通文本模式只接受合法 UTF-8；`binary-body-mode=true` 时 `body` 使用 Surge 风格的 `Uint8Array`，不提供 `bodyBytes` 别名。字符串转 UTF-8 和字节数组转 Go 都发生在明确的宿主边界，并复制到受控内存，禁止把任意 Go string 当作合法 UTF-8 或直接暴露 Go 切片生命周期。脚本对 `body` 的原地修改不会自动提交，仍须通过 `$done` 返回。

`console.log(...)` 只产生有长度和频率上限的结构化日志；网络、存储、通知和 timer API 见后续小节。所有宿主 API 都检查 Session 是否仍存活，拒绝 `$done` 后的新工作或回调。

#### Header 表示

内部 Header 是大小写不敏感的多值映射。通用 JS 对象值允许：

- string：一个 Header 值；
- string[]：保留同名重复值，避免把 `Set-Cookie` 等字段错误地用逗号拼接。

同时接受 Surge 官方文档中的有序数组形式 `[{field: 'Set-Cookie', value: '...'}, ...]`，请求和响应返回均归一到同一个多值映射。其他类型、非法 Header 名、CR/LF 注入均使本次脚本结果无效；不增加其他软件的 Header 表示形式。

### 5.4 `$done` 结果契约

#### 通用规则

- `$done` 每次执行必须恰好调用一次；重复调用记录错误并使本次脚本结果无效，不沿用“忽略后续调用”的平台行为。
- `$done` 可以在顶层、Promise callback、timer 或网络 callback 中调用；未调用、抛出异常、超时、取消或字段类型非法均按脚本失败处理。
- `$done` 只提交当前类型允许的结果并结束 Session；之后 resolving 的 Promise、网络响应和 timer 不再进入 QuickJS。
- 无参数和空对象对 HTTP 均表示不修改；cron/event 忽略结果；generic 接受空结果或 `{title,content}`。不提供 Loon 旧版裸 `$done()` abort 或 QX 规则相关结果形式。

#### Request Script

| 结果 | 行为 |
| --- | --- |
| `$done()` / `$done({})` | 不修改 |
| `$done({url})` | 替换当前 URL |
| `$done({method})` | 替换方法；仅接受合法 HTTP token |
| `$done({headers})` | 用提供的 Header 集合替换整个当前 Header 集合 |
| `$done({body})` | 用 UTF-8 字符串或 Uint8Array 整体替换 Body |
| `$done({response: {...}})` | 跳过回源，本地合成响应 |
| `$done({abort: true})` | 按明确终止动作关闭连接 |

合成响应允许 `status`、`headers`、`body`，进入统一响应 schema 校验，不重新进入 Response Rewrite/Script 管线。

#### Response Script

| 结果 | 行为 |
| --- | --- |
| `$done()` / `$done({})` | 不修改 |
| `$done({status})` | 修改数字状态码 |
| `$done({headers})` | 替换整个响应 Header 集合 |
| `$done({body})` | 用 UTF-8 字符串或 Uint8Array 整体替换 Body |

一旦提供 `headers`，它替换整个集合，而不是只合并出现的键；这与 Surge 的结果模型一致。只想修改一个字段的脚本应先读取并返回完整集合。状态码始终是数字，不接受 QX 历史样例中的 HTTP 状态行字符串。

### 5.5 失败提交边界

推荐采用**动作级事务**：

1. Script 或 JQ 执行前保存该动作前的当前状态。
2. 成功且结果合法才一次性提交。
3. 失败只回滚当前动作，此前已经成功的独立 Rewrite 保留。
4. 如果是当前阶段第一个动作，效果等同于放行原始内容。

这里“原始内容”解释为“失败动作之前的内容”。若需求是任一失败都恢复整个请求的最初状态，则需改为 Exchange 级事务，见待确认问题。

### 5.6 异步 Session、Promise 与 Timer

每次运行只有一个固定 owner 串行访问 QuickJS，其他线程只投递数据，不持有或调用 JSValue：

```text
执行顶层源码
  → 循环执行 pending jobs，直到当前没有立即可运行 job
  → 若已 $done，进入清理
  → 否则等待有界事件队列中的 timer / HTTP / cancel / deadline
  → 在 owner 上调用对应 callback，再执行新增 pending jobs
  → 重复直到 $done、异常、超时或取消
  → 取消子请求与 timer，拒绝迟到事件，销毁 Context/Runtime
```

- 事件队列、单次 pending-job 轮次和回调结果大小都有上限，防止 microtask 或完成事件饿死取消与 deadline；每轮后都检查取消状态。
- 所有异步工作共享 Session 的总 deadline。子请求自己的 timeout 只能更短，不能延长 Session；等待队列中的时间也计入总时长。
- 提供受限 `setTimeout(callback, delay, ...args)` 和 `clearTimeout(id)`。限制 pending timer 数、参数大小和最小/最大延迟，最大延迟也不能超过 Session 剩余时间。
- 不提供 setInterval、通用循环任务或后台常驻 timer；需要重复工作时应由 cron 触发新的独立 Session。
- `$done` 是终止点：其后不能再注册网络、timer、存储或通知工作；已经排队的 callback 被丢弃，不把它当作第二次脚本运行。
- HTTP Session 失败按 fail-open 回滚当前 Script；cron/event/generic 失败只记录 `script-timeout`、`script-cancelled` 等原因。Core 停止优先于所有计时和网络完成事件。

### 5.7 `$httpClient` 与脚本网络

HTTP request/response、cron、event、generic 共用同一个异步 `ScriptHTTPExecutor`，只提供 Surge 风格 callback：

```text
$httpClient.get/post/put/delete/head/options/patch(request, callback)
callback(error, response, data)
```

response 含数字 status 和 headers；data 按文本/二进制模式为 string 或 Uint8Array。网络错误通过 error 交给脚本，脚本仍可生成替代结果并 `$done`。不实现 `$task.fetch` 或第二套 Promise 网络 API。

#### 请求与路由

1. 支持 url、method、headers、string/Uint8Array body，以及明确列出的 options；非法 URL、Header、方法和 Body 类型在发起前拒绝。
2. 子请求由 Go Core 发起，使用 Core 当前路由和出站策略，不经过 Dart。`policy` 只能选择快照中已存在的出站，不能把任意配置文本注入 mihomo。
3. 子请求携带内部 Session 标记并**绕过全部 HTTP Rewrite/Script**，避免 request 脚本递归触发自身。流量记录 parent session ID、脚本标识和实际出站，便于审计；该标记不发送到网络上。
4. `auto-redirect` 有最大跳数，每次跳转重新校验 scheme、Header 和大小；`auto-cookie` 若启用，只使用 Session 级临时 CookieJar，不与其他脚本或全局 Core 请求共享。
5. `binary-mode` 使用 Uint8Array，请求和响应字节都受独立上限约束。普通文本 data 必须是合法 UTF-8；非法 UTF-8 通过 callback error 返回，不做有损替换后静默返回。
6. 默认校验 TLS。insecure 等危险选项不支持并给出诊断；`policy-descriptor` 等任意临时策略配置也不进入本次子集。

#### 超时、容量与失败

- `$httpClient` 的 timeout 数字按秒解析，转换为 Go duration 后取 `min(requestTimeout, sessionRemaining)`；没有毫秒或其他方言的单位分支。
- 每个 Session 限制请求数，全局限制脚本子请求并发、请求/响应 Body、重定向次数和排队时长。队列满时立即把受控错误交回 callback，不阻塞 Core 网络线程。
- 只有网络完成后脚本未正确 `$done`，才按 Session 失败处理；HTTP 脚本失败继续遵循 fail-open。
- `$done`、Session 超时、授权撤销或 Core 停止都会取消尚未完成的子请求。网络完成回调只复制有界结果并投递队列，不在 Go HTTP goroutine 上执行 JS。

### 5.8 cron、event 与 generic

#### cron

- 接受 5 字段和前导秒的 6 字段表达式，编译为内部 CronSpec；使用 Core 已初始化的 `time.Local`，不另建一套 Dart 时区。
- Core 和有效快照就绪后安装 schedule，计算下一次本地墙上时间并用有界 timer 等待。Core/VPN 停止、模块禁用或授权撤销时全部取消。
- 不注册 Android AlarmManager/WorkManager，不唤醒已停止的应用，不承诺设备休眠时精确触发。
- 错过的时间点不补跑、不连续追赶；恢复运行后只计算下一次。若同一脚本上次运行尚未结束，本次跳过并记录 `cron-overlap`，不同脚本仍受全局并发限制。
- 热更新先取消旧 schedule，再安装新 schedule，旧 schedule 的迟到事件用 generation ID 丢弃。高频表达式只产生资源警告和诊断，不引入 Surge 的 iOS `wake-system`。
- 注入 `$cronexp`；必须 `$done`，返回结果忽略。

#### event

| 内部事件 | 来源与执行时机 | 约束 |
| --- | --- | --- |
| network-changed | 接 `handleNetworkChanged()` 所在网络重置链路，在网络重置完成后投递 | 去抖并合并同一批系统回调；事件不含未经验证的来源专属字段 |
| engine-started | Core、有效快照和 Scheduler 均就绪后 | 每次 Core generation 至多一次；重连 Flutter 不重复触发 |
| profile-reloaded | 新配置快照完整构建并成功发布后 | 构建失败或仅重连 UI 不触发 |
| notification | Android 原生层接受一条脚本通知后 | 仅指本功能脚本通知，不监听其他 App 或 VPN 前台通知；该事件内禁止再次 post |

事件输入为 `$event.name` 和有界 `$event.data`。每次事件执行该快照内所有启用且匹配的 Surge 风格脚本，不保留 Loon 旧版“只执行第一条”或 QX event 名称的映射。

事件队列有界并带 generation ID；队列满时记录丢弃，Core 停止时清空，快照替换后旧 generation 的排队事件不得进入新 Session。cron/event 的失败不存在 HTTP fail-open 对象，只记录并继续后续独立任务。

#### generic

- 只能通过现有 `mitm.runScript` 扩展入口或对应 UI 手动运行；参数是已授权快照中的 script ID/name 和有界结构化参数，**不接受调用方传入任意源码**。
- Core 未运行时返回明确的 `core_unavailable`；找不到、未授权或类型不是 generic/cron/event 的可手动运行项时返回结构化错误。
- 注入 `$trigger='generic'`、字符串 `$argument` 及必要的 `$environment.params`，不接受 QX event-interaction 作为入口。
- `$done({title,content})` 以结构化结果返回 UI，这是 FlClash 对 Surge 手动运行结果的扩展；空结果表示执行成功但无展示内容。style/icon/Panel 布局不进入本次范围。
- 手动运行 cron/event 脚本时使用 `$trigger='manual'`，并由 `$script.type` 保留 cron/event，不伪造 cron 到期或系统事件；`$cronexp`/`$event` 仅在对应脚本类型中填入规则已有的静态元数据。

### 5.9 全局持久化

在 Go Core 内实现唯一 `ScriptStore`，只提供 Surge 风格 API：

| API | 行为 |
| --- | --- |
| `$persistentStore.write(value, key?)` | 内部规范值为 string；非字符串按 Surge 语义 JSON 序列化；value 为 null 时删除；省略 key 时以 script-path 形成默认键 |
| `$persistentStore.read(key?)` | 读取字符串；不存在返回 null；省略 key 时使用同一 script-path 默认键 |

所有已授权脚本共享同一个键值空间。读取不持有 Engine 全局锁，默认键只决定 key 的生成方式，**不构成隔离命名空间**：不同模块使用相同最终 key 会互相覆盖，任何脚本也能删除其已知的相同 key。授权页和模块详情必须明确提示这一点。不提供 QX `$prefs`、Loon remove/removeAllValues 或第二套存储 API。

- 启动时从 Core 已有的应用私有目录恢复；运行中保存内存快照，写入串行化，通过同目录临时文件、`fsync`、原子 rename 和必要的目录同步提交，避免崩溃留下半文件。
- key、单值、总容量和写频率都设上限；超出返回 false/受控错误并记录，不阻塞其他 HTTP 转发。删除也经过同一串行 writer。
- `$persistentStore.write` 是同步调用，因此“成功”定义为原子落盘成功，不只是进入内存队列。QuickJS interrupt 无法强停正在执行的文件 I/O；必须通过小值限制和本地私有文件降低阻塞风险，并承认硬 deadline 不能中途终止该宿主调用。
- 损坏文件启动时隔离并记录，不用空存储静默覆盖唯一可能恢复的数据；具体备份保留数量在实现时固定并测试。
- 该存储不是加密秘密存储，不承诺保护脚本写入的令牌免受已获得应用私有数据访问权的攻击者读取。

### 5.10 原生通知

只支持 Surge 风格 `$notification.post(title,subtitle,body,options?)`，不提供 QX `$notify` 或 Loon 附件/延迟形式。调用统一转换成有界结构：

```text
ScriptNotification{id, sessionID, scriptID, title, subtitle, body, options}
```

Go 只生成结构化请求，Android 原生服务负责权限、channel、NotificationManager 和 PendingIntent。建议在 gomobile 边界增加独立回调，而不是复用 Flutter `SetEventListener`：

```go
type ScriptNotificationHandler interface {
    Post(data []byte) error
}
```

具体导出名可在实现时遵循现有 Core 封装，但所有回调方法必须返回 `error`，Go 侧必须处理 nil handler、Java 异常和并发注销。注册与注销跟随 Android 原生服务/Core 生命周期，不跟随 Flutter 页面。

- 使用独立的脚本通知 channel 和通知 ID 空间，不修改、不覆盖 VPN 前台服务通知。
- Android 13+ 通知权限被拒绝时返回受控失败并记录，不让异常穿透 JNI 或使 Core 崩溃。可向 JS 返回 bool 表示原生层是否接受；该返回值是 FlClash 扩展，不作为 Surge 完整兼容承诺。
- 初期 options 只支持明确校验的 open-url 和 clipboard。open-url 只允许预期 scheme 并由安全 PendingIntent 打开；clipboard 需要前台/系统限制允许时执行。media-url/base64 图片、复杂附件和延迟投递等未完整设计的能力显式不支持。
- Flutter detach 后原生通知仍可工作。Core 停止时取消尚未交给 NotificationManager 的请求；已经展示的系统通知不承诺自动撤回。
- 原生层接受通知后可投递 notification event，包含 identifier 和基础文本。该事件 Session 中的 `$notification.post` 必须返回受控错误，防止通知循环；notification event 本身也受全局并发和去重限制。

## 6. Rewrite 匹配、语法与执行模型

### 6.1 只接受 Surge 子集

用户入口只接受本文定义的 Surge URL/Header/Body Rewrite 与 Script 子集，不再把 QX/Loon 语法转换为内部规则。`reject-200` 是唯一明确列出的 FlClash 自有动作扩展，其他自有语法不在本方案中增加。

示意内部结构不是新的用户配置格式：

```yaml
id: module/rule
order: 123
phase: request-header | request-url | request-body | request-script |
       response-header | response-body | response-script
match:
  url-regex: ...
action:
  type: header-set | url-replace | body-replace | jq | script |
        redirect | abort | synthetic-response
  ...
```

Dart 解析器输出结构化字段；Go 在配置加载时编译正则、JQ 和脚本准备数据。Core 方法 envelope 中传结构化 JSON，不把结构化参数再次编码成字符串。cron/event/generic 不伪装成 HTTP RewriteRule，而由同一快照中的 `ScriptSpec{id,trigger,source,argument,limits}` 表达；HTTP Script 通过 action 引用同一 ScriptSpec，共用授权、源码和异步执行器。

### 6.2 匹配模型

外部匹配条件只接受 Surge 子集实际需要的**完整 URL 正则**；规则类型决定 request/response 及 Header/Body/Script 阶段。不引入 Loon 新版的方法、Header、状态码、AND/OR 条件，也不自行增加 NOT、脚本谓词或网络条件。

每个 Exchange 同时保存：

- `originalURL`：进入 MITM 时的 URL；
- `currentURL`：经过透明 URL Rewrite 或 Request Script 后的 URL。

所有规则默认匹配 `originalURL`，避免阶段顺序改变规则命中集合；`currentURL` 只用于实际上游请求和脚本上下文。若 Surge 官方行为用例证明特定规则类型必须匹配改写后 URL，应在该规则类型中明确修正并测试，不增加多方言分支。

正则使用现有 `regexp2` 能力并设置匹配超时。它不是 ECMAScript 正则的完全等价实现；flags、lookaround、backreference、Unicode 等必须建立兼容样本，未通过的特性显式报告，不做静默近似替换。

### 6.3 固定执行管线

```text
请求进入
  → Request Header Rewrite（顺序执行）
  → URL Replace / Redirect / Reject（按规则冲突模型）
  → Request Body Regex / JQ（顺序执行）
  → Request Script（第一条完整命中）
  → 回源，或本地合成响应
  → Response Header Rewrite（顺序执行）
  → Response Body Regex / JQ（顺序执行）
  → Response Script（第一条完整命中）
  → 统一 framing 校验并写回
```

这是 FlClash 的统一管线，采用 Surge 的“Body Rewrite 后执行 Script”模型；不实现其他软件的 Body Rewrite 与 Script 互斥规则。

### 6.4 优先级与冲突处理

1. **唯一顺序：**编译器按现有模块装配顺序和模块内原始顺序分配单调递增 `order`。禁止依赖 Go map 遍历顺序。
2. **Header/Body 修改：**同阶段所有匹配的非终止规则按 `order` 执行；后一条读取前一条的结果。
3. **URL 替换：**只采用第一条产生有效 replacement 的规则，不连锁执行后续 URL 替换。
4. **Redirect/Reject/Abort：**第一条终止动作短路；不回源，不执行后续 Body 或 Script。
5. **Script：**每个 request/response 阶段最多一条，选择第一条完整命中的规则。
6. **失败：**非终止 Rewrite、JQ、Script 失败按动作级回滚并继续；明确终止动作本身不是失败，不能 fail-open 成继续回源。
7. **本地响应：**redirect、reject、Request Script 合成响应直接写回，不重新进入 Response 阶段，避免递归和重复修改。

不支持项在编译快照前形成诊断，不参与运行；其他可执行规则是否继续运行沿用模块启用策略，但 UI/日志不得把“已解析”显示成“已执行”。

### 6.5 声明式 Rewrite 与 JS 的边界

| 能力 | 声明式 Rewrite/JQ | JS |
| --- | --- | --- |
| 固定 URL/Header/Body 替换 | 首选 | 可用，但成本更高 |
| JSON 结构增删改 | 首选 JQ | 需要自定义逻辑时使用 |
| 多条件组合、顺序修改 | 首选 | 不作为通用匹配器 |
| 简单 reject/redirect/mock | 首选 | 仅动态生成响应时使用 |
| 跨字段计算、复杂文本处理 | 不扩展声明式语法 | 适合 |
| 流式增量修改 | 本期均不支持 | 本期不支持 |
| 脚本网络、全局存储、通知、timer | 不提供 | 由受限异步 Session 提供，所有触发类型共用 |
| cron、event、generic 调度 | 不属于 HTTP 规则匹配 | 由 Core Scheduler/Event 管理器触发，不回填成 HTTP 条件 |

声明式规则负责可静态校验、可缓存、可预测的工作；JS 处理声明式规则难以表达的局部逻辑，以及明确纳入的异步任务。JQ 不是 JS 的替代品，JS 也不应成为所有规则的默认执行方式。HTTP 子请求绕过 Rewrite/Script 是防止递归的内部边界，不是声明式规则可关闭的选项。

## 7. Reject、Redirect 与本地响应设计

### 7.1 内部动作拆分

内部至少区分：

```text
abort
synthetic-response(status, headers, body)
redirect(status=302|307, location)
```

不能继续使用一个“所有 reject 都返回 200”的内部分支。

### 7.2 单一动作语义

| 配置或结果 | FlClash 内部语义 | 说明 |
| --- | --- | --- |
| Surge URL Rewrite `reject` | 明确终止请求，不合成 200 | 具体连接表现仍需官方行为用例锁定 |
| Surge URL Rewrite 302/307 | `redirect(status, location)` | 本地生成重定向响应 |
| FlClash `reject-200` | `synthetic-response(200, empty)` | 自有扩展，不声称是 Surge 语法 |
| Request Script `$done({response: ...})` | `synthetic-response(status, headers, body)` | 只接受本文响应 schema |

QX/Loon 的 reject、reject-img、reject-dict、reject-array、reject-video 等名称均不进入新的执行语法；不得因为当前项目已有解析代码而静默映射为上述动作。

### 7.3 `reject-200` 的精确语义

- 在请求回源前命中并短路。
- 返回最终 HTTP 200，而不是 100～199  interim response。
- Body 长度为零，`Content-Length: 0`。
- 不保留上游 `Content-Encoding`、摘要、缓存验证器或与原资源相关的 Header，因为根本没有回源。
- 不执行 Request/Response Script，也不进入 Response Rewrite。
- HEAD 同样没有 Body；204/304 等无 Body 状态不能附加文本或图片。
- 合成最终响应只接受 200…599；不把 1xx 当作最终本地响应。

### 7.4 Redirect

- 初期仅支持 302 和 307。
- 校验目标为绝对 HTTP/HTTPS URL，拒绝 CR/LF 和非法 scheme。
- 在本地生成 `Location`，不实际回源到原 URL。
- 不在 Core 内自动跟随重定向，是否跟随由原 HTTP 客户端决定。

## 8. JQ 操作 Response Body

### 8.1 选型

推荐 [gojq](https://github.com/itchyny/gojq)，理由：

- 纯 Go、可嵌入，不必因为已允许 cgo 再引入第二个原生运行时。
- 支持 `Parse`＋`Compile`，编译后的 `*Code` 可并发复用。
- `RunWithContext` 可接入统一 deadline。
- 默认不开放 OS 环境变量，module loader 和 input iterator 默认关闭，适合最小权限模型。

gojq 与 C jq 并非完全一致：对象键顺序不保留，部分正则 backreference/lookaround、函数和 JSON 扩展存在差异。兼容声明应写“gojq 子集”，不能写“完整 jq”。

### 8.2 执行契约

1. 配置加载时编译表达式；编译失败的规则不执行并报告。
2. 输入必须是**一个完整合法 JSON 值**，不依赖 `Content-Type` 猜测；空 Body、多个 JSON 值或尾随非空内容均失败。
3. JSON 解码保留数字精度，避免不经思考地把所有数字转成 float64。
4. 用 `RunWithContext` 执行，遍历输出时同时限制输出数量、总字节和 deadline。
5. **恰好一个输出：**归一化后序列化为新的完整 JSON Body。
6. **零输出：**保留该动作前的 Body，与 Surge empty output 行为一致。
7. **多个输出、运行错误、超时或结果超过限制：**回滚当前 JQ 动作，保留此前成功 Rewrite，并记录。
8. 输出序列化使用 gojq 提供的 Marshal 归一化能力处理 `json.Number`、`*big.Int` 等，再生成 JSON，避免直接对任意 gojq 值做不合适的类型假设。

“恰好一个输出”是 FlClash 的明确限制，不声称 C jq 或三款软件都只允许一个输出。

### 8.3 与其他动作的配合

- Request/Response Body Regex 与 JQ 都按统一 `order` 执行。
- 每条 JQ 读取上一条成功动作后的 Body；如果此前 Regex 使 JSON 非法，JQ 失败并只回滚自身。
- Response JQ 先于 Response Script，Script 看到的是 JQ 成功提交后的 Body。
- 只接受 Surge 风格的 Body JQ 规则入口；不实现 Loon JSON add/replace/delete 或 QX JQ 规则名称。

### 8.4 安全边界

- 不启用 `input`/`inputs`、文件 module loader、环境变量或自定义 Go 函数。
- 不将无限输出视为可通过截断解决的正常结果；检测到第二个输出即失败。
- 对输入、输出和中间结果设置统一资源边界；gojq 的上下文取消不能替代 Body 大小限制。

## 9. HTTP Body 读取、修改与流式回退

### 9.1 总原则

1. 没有命中需要 Body 的规则时，Body 保持原始流式转发，不无理由读取 1 MiB。
2. Regex、JQ、JS 都是**完整 Body 动作**，本期不提供增量流式修改。
3. 请求在回源前、响应在写回客户端前做缓冲决策，因此两侧都能安全回退。
4. 任何失败回退都必须恢复原始字节、原始编码和原始 framing；不能回写截断内容。
5. 网络读错误不是脚本 fail-open 能修复的错误；已发生的连接 I/O 错误按原连接语义处理，不伪造成功响应。

### 9.2 无修改路径

- 先根据阶段、URL、方法、Header、状态、`requires-body` 等判断是否有候选 Body 动作。
- 没有候选动作时直接转发原 `io.ReadCloser`。
- 如果候选动作在后续 Header 匹配中被排除，不提前消费 Body。
- HTTP/2 当前的预读路径也必须改为相同的按需模型。

### 9.3 有界读取与安全回退

建议把“原始压缩字节上限”和“解码后字节上限”分开。可暂时沿用现有 1 MiB 作为两者的待基准初值，不把它当作已确认的新需求。

#### 原始字节超限

1. 从原流最多读取 `rawLimit + 1` 字节到有界 buffer。
2. 未超限且 EOF：得到完整 raw Body，可继续解码。
3. 超限：不执行 Body 动作，用以下逻辑恢复原流：

```text
originalBody = MultiReader(rawPrefix, remainingOriginalBody)
```

外层 Close 仍关闭原始流。保留原 `Content-Length`、`Content-Encoding`、`Transfer-Encoding` 等 Header，不把 buffer 截断后回写。

#### 解码后超限

1. raw Body 已在上限内完整保存。
2. 解码器同样使用 `decodedLimit + 1` 检测。
3. 超限或解码失败：丢弃解码结果，以完整 raw bytes 重建 Body，恢复原 Header。
4. 不因 br/gzip 解压成功就允许无限扩张，以防解压炸弹。

### 9.4 编码与解码

#### HTTP Content-Encoding

初期只支持当前已有的单重：

- gzip；
- deflate；
- br。

多重、未知编码或解码失败时跳过 Body 修改并 fail-open。修改成功后先得到解码后的完整新 Body，初期以 identity 写回，不重新压缩：

- 移除 `Content-Encoding`；
- 移除 `Transfer-Encoding`；
- 重算 `Content-Length`；
- 对 Request/Response 的 Go 对象同步更新 Body、ContentLength 和相关字段，避免只改 Header 字符串。

失败回滚则恢复原始编码字节和对应 Header。

#### 字符编码

- 普通文本模式只接受合法 UTF-8。
- 非 UTF-8 charset 或非法 UTF-8：跳过文本 Regex、文本 JS 和 JQ。
- 二进制模式不经过 charset 转换。
- 不自动进行 Base64、URL form、multipart 或 protobuf 解码；脚本若只做字节级修改，只能使用明确的二进制 Body API。

### 9.5 Body 修改后的其他一致性

内容改变后，删除已不可信的强校验或摘要字段，至少包括：

- `ETag`；
- `Content-MD5`；
- `Digest` / `Content-Digest`；
- 其他实现时已确认会覆盖 Body 的强校验字段。

不能删除 `Cache-Control` 等仍有独立语义的通用字段。若动作只改 Header、不改 Body，不应无条件删除这些字段。

### 9.6 协议矩阵

| 场景 | 本期 Body 行为 |
| --- | --- |
| HEAD | 不生成或修改 Body；Header 规则仍可执行 |
| 1xx、204、304 | 不生成 Body；合成响应也遵守 |
| 206 Partial Content | 初期跳过 Body 修改，避免 Range/长度语义失效 |
| chunked Request | 初期跳过 Request Body 覆盖并记录；与 Surge 的限制保持一致 |
| `Expect: 100-continue` | 初期跳过 Request Body 覆盖 |
| chunked Response | 可在完整缓冲、无 Trailer 且修改成功后重算长度；失败则原样回退 |
| Request/Response Trailer | 初期有 Trailer 时跳过 Body 修改，避免 EOF 后才完整的 Trailer 与摘要失效 |
| SSE、无限流、gRPC | 不做完整 Body 修改，保持流式 |
| WebSocket 升级 | 不进入普通 HTTP Body Rewrite |
| 非 UTF-8 文本 | 文本动作跳过；二进制动作仅在明确配置时执行 |
| 多重或未知 Content-Encoding | 跳过并原样转发 |

### 9.7 性能影响

成本主要来自：

- 原始 Body、解码 Body、JS/JQ 输入、结果和日志的多份副本；
- gzip/br 解压与 JS/JQ 全量执行；
- 每次运行创建 Runtime、JS 编译和 Go/C 边界转换；
- Promise、timer、子请求和事件队列延长 Session 存活，增加峰值内存；
- cron/event 与 HTTP Script 同时运行，形成额外 CPU、网络和通知负载；
- 全局存储同步落盘可能阻塞单个 Session 的 owner；
- 多规则顺序处理同一 Body；
- HTTP 脚本等待网络或 timer 时阻塞回源或响应写回，增加尾延迟。

对应措施：

- 先用廉价条件筛选，按需读取；
- 快照缓存源码、正则和 JQ 编译结果；
- 每次 Exchange 至多一条 Request Script 和一条 Response Script；
- 限制 JS/JQ/子请求/非 HTTP Session 并发，避免 CPU、内存或网络被少量任务耗尽；
- cron 不补跑且同一脚本不重叠，network 事件去抖，事件队列有界；
- 日志异步且有界，不在请求线程等待 UI；通知走独立有界原生回调；
- 合并可静态合并的声明式动作，但不改变可观察顺序；
- 以 p50/p95/p99、RSS、GC、CPU、电量和失败率评估，不采用其他平台的桌面基准代替 Android 数据。

建议初始实验值可设为 Body 1 MiB、JS Heap 16 MiB、较小 JS 栈和亚秒至数秒级 HTTP Script/JQ 超时，但这些不是已确认需求。cron/event/generic 可单独测量其 Session 预算，不直接复制任何来源软件的平台默认值。具体数值、网络子请求数、timer 数、存储容量、通知速率、规则 timeout 的全局硬上限和并发数必须由 Surge 目标样本及 Android 真机基准确定。

## 10. 安全、授权、日志与热更新

### 10.1 最小权限

- 使用 bare QuickJS Context，不注册 std/os、文件、进程、Worker、动态模块或引擎默认 timers；只注册本文定义的受限 API。
- 脚本只能使用模块资源 store 中已下载、内容寻址且已授权的源码。generic 也只能按快照 ID/name 运行，不能执行任意字符串。
- 不加载任意路径，不开放原生模块，不执行持久化字节码。
- 正则、JQ 和每个异步 Session 都有 deadline；Body、输出、日志、事件队列、timer、子请求和并发都有上限。
- cgo 适配层按不受信任输入处理：校验长度、类型、NULL、异常和释放顺序；任何 Go/Java 回调都不能在错误线程直接访问 QuickJS。
- 脚本网络等价于让远程模块发起请求，存在 SSRF、回环/内网访问和敏感 Header 泄露风险。默认只允许 HTTP/HTTPS、校验每次重定向、限制策略选择，并在授权中显式提示；是否进一步禁止私有地址留作待确认项，不能静默声称已经阻止 SSRF。
- 全局存储没有模块隔离，通知可产生用户可见副作用；这两项都属于授权能力，不是无风险的便利 API。

### 10.2 授权

沿用现有模块脚本授权原则：授权范围覆盖声明中的每一行脚本和实际执行的内容哈希。更新增加脚本或改变内容时，模块应保持关闭，直到重新授权。授权 UI 尚未落地前，不应把任何脚本执行视为可发布完成。

授权摘要至少区分并说明：

1. HTTP 流量读取/修改与本地响应；
2. cron/event/generic 在 Core 运行期间执行；
3. 通过 Core 路由发起网络请求及可能的内网访问；
4. 所有脚本共享、可互相覆盖和删除已知键的持久化空间；
5. Android 原生通知及 open-url/clipboard 副作用。

仅展示脚本行数和哈希不足以覆盖这些风险。Android 通知运行时权限与模块脚本授权是两道独立门槛，任一被拒绝都不能绕过另一项。

### 10.3 日志与诊断

每次执行可记录：

- 模块、规则、脚本内容哈希短标识；
- request/response 阶段或 cron/event/generic 触发类型、事件名；
- 命中、修改、合成响应、跳过或失败；
- 执行耗时、Body 原始/解码大小、子请求数、实际策略和 parent session ID；
- cron missed/overlap、事件去重、存储失败、通知权限等结构化状态；
- 结构化原因，如 `script-timeout`、`script-cancelled`、`jq-multiple-output`、`body-too-large`、`unsupported-charset`。

默认不记录完整查询参数、Authorization/Cookie 等认证 Header、Body、持久化值或通知正文。日志进入 Core 现有有界、非阻塞事件通道；Flutter detach 时不为无人消费的每条脚本日志做昂贵编码。脚本通知不能依赖该事件通道。

### 10.4 快照与锁

- 配置构建在请求路径外完成。
- 新快照完整构建后原子替换；在途请求和 Session 继续使用旧快照。
- Scheduler/Event 订阅带 generation ID；替换时取消旧 schedule，Core 停止时取消所有 Session 和子请求。
- 执行 JS/JQ/正则、等待异步事件或存储写时不持有 Engine 全局 mutex。
- 快照只含不可变数据；QuickJS Runtime、JSValue、gojq 迭代器、Exchange、Session 和 CookieJar 状态不跨运行共享。ScriptStore 是唯一明确共享且有并发控制的可变状态。

## 11. 分阶段实现建议与验证门禁

以下是后续实现顺序，不是本轮编码内容。

### 阶段 A：QuickJS/cgo 技术验证

- 固定 QuickJS-NG 版本和窄 cgo API。
- 验证 gomobile 对 Android 各目标 ABI 的构建、链接和包体变化。
- 验证无限循环中断、pending jobs、JS 内存上限、栈上限、异常和重复销毁。
- 对 Runtime/Value 做异步泄漏与压力测试；检查 Flutter detach 后仍运行。
- 用真实兼容样本比较 QuickJS-NG、官方 QuickJS 和 Sobek，不通过则回退 Sobek。
- 将 `profile.evaluate` 作为首个真实业务验证，先通过 Go/host 引擎测试和 Android arm64 真机门禁，再覆盖全部 ABI；按第 12 节完成切换后才允许删除 `flutter_js`。

### 阶段 B：结构化规则与基础 Rewrite

- Dart 只输出接受的 Surge 子集和顺序元数据，Core 改为不可变结构化快照；其他格式显式报告不支持。
- 修复 URL target 应用、response 正则和请求 Body 接入。
- 实现 Header/URL/Body 的顺序、冲突和终止模型。
- 落实 Surge reject/redirect 子集及 FlClash 自有 `reject-200`。

### 阶段 C：安全 Body 管线与 JQ

- 同时改造 HTTP/1 和 HTTP/2 的按需读取。
- 实现 raw prefix＋remaining stream 回退、双大小上限、解码与 framing。
- 接入 gojq 和完整输出契约。

### 阶段 D：异步 Session 与脚本网络

- 接入公共上下文、HTTP `$done` schema、文本/二进制 Body、合成响应和受限 timer。
- 实现固定 owner、pending jobs、有界事件队列、统一 deadline 和迟到回调清理。
- 落地 ScriptHTTPExecutor、单一 `$httpClient` API、Core 路由、防递归标记和容量控制。
- 建立 Surge 目标脚本的异步兼容样本，不支持项显式展示。

### 阶段 E：cron、event 与 generic

- 实现 Core 级 Scheduler、5/6 字段 cron、本地时区、missed-run 和 overlap 策略。
- 接入四类事件、generation ID、network 去抖及 notification 防循环。
- 扩展现有 `mitm.runScript` 为按已授权 ID/name 手动运行，返回 generic 展示结果。
- 验证 Core 停止、热更新和 Flutter detach 的取消语义。

### 阶段 F：全局存储、原生通知与发布门禁

- 实现串行 ScriptStore、Surge `$persistentStore`、原子落盘、启动恢复和按键删除。
- 增加独立 Android 原生通知回调、channel、权限和 PendingIntent 校验。
- 落地覆盖网络/全局存储/通知风险的脚本授权和诊断 UI。
- 全部授权、生命周期、安全和真机性能门禁通过前不发布脚本能力。

### 11.1 必测矩阵

| 类别 | 至少覆盖 |
| --- | --- |
| 语法边界 | Surge 目标子集、FlClash `reject-200`；QX/Loon 规则与 API 明确拒绝且不执行 |
| 顺序 | 多 Header/Body 规则、URL 首条有效、Script 首条命中、终止短路 |
| `$done` | 顶层/异步空调用、空对象、重复调用、未调用、异常、未 resolve 的 Promise、非法 Header/URL/状态 |
| 异步 | callback 与 Promise 完成、async IIFE、pending-job 饥饿、timer 取消、总超时、`$done` 后迟到回调 |
| Body | 空 Body、合法/非法 UTF-8、二进制、重复 Header、chunked、Trailer、HEAD/204/304/206 |
| 编码 | identity、gzip、deflate、br、解码失败、解压炸弹、修改后 identity 写回 |
| 超限 | raw 超限、decoded 超限、输出超限；回退字节与原始输入逐字节一致 |
| JQ | identity、空输出、多输出、无限输出、错误、超时、大整数、键顺序差异 |
| 协议 | HTTP/1.1、HTTP/2、SSE、gRPC、WebSocket、Expect |
| 脚本网络 | `$httpClient` 所有方法、秒单位、Core 路由、防递归、重定向、Cookie 隔离、二进制、非法 UTF-8、请求数/并发/Body 上限 |
| cron | 5/6 字段、本地时区、Core 启动/停止、热更新 generation、missed run 不补跑、overlap 跳过、设备休眠 |
| event | network 去重、engine-started 一次性、profile 发布失败不触发、notification 防循环、队列满与旧 generation |
| generic | 仅已授权 ID/name、任意源码拒绝、Core unavailable、参数边界、`{title,content}`、手动运行不伪造系统事件 |
| 存储 | Surge `$persistentStore`、script-path 默认键、跨模块共享、并发写、按键删除、容量/频率上限、崩溃恢复、损坏文件、非字符串序列化 |
| 通知 | Android 权限允许/拒绝、独立 channel/ID、open-url/clipboard、Flutter detach、Java 异常、Core 停止时的待发送请求 |
| 生命周期 | 热更新、在途旧快照、Flutter detach、VPN 停止、授权撤销、模块更新后重新授权 |
| Go/cgo | `go test -race`、ASan/压力测试、所有 Android ABI、gomobile、JNI 回调 error、包体与 RSS |
| 性能 | 无规则流式基线、仅声明式、JQ、同步/异步 JS、并发连接、子请求、长连接、存储写和真机 p99 |

MITM 测试只使用保留域名和中立样本，不把真实第三方模块、广告或跟踪端点写入测试。

## 12. `flutter_js` 移除可行性评估

### 12.1 结论

**有条件可行，且推荐最终移除；不能在 profile 脚本迁移前直接删除依赖。** 推荐让 HTTP Rewrite 与 profile 转换共用 Core 内的 QuickJS-NG 引擎，但保留两套独立的执行入口、上下文和资源策略。只有 `profile.evaluate` 的语义、Android 真机、全部 ABI 和下游回归门禁全部通过后，才切换默认实现并删除 `flutter_js`。

如果 QuickJS-NG 验证失败，Sobek 也只有通过同一组 profile 兼容与资源门禁后才能成为替代实现。若两者均未通过，安全结论是暂时保留 `flutter_js`，而不是降低现有脚本兼容性或取消超时、内存限制来促成删除。

HTTP Rewrite 与 profile 迁移可以分阶段交付：Core 引擎尚未具备迁移条件时，现有 profile 功能继续保持原样，不阻塞声明式 Rewrite 的开发；但不能宣称已经统一引擎或已经移除插件。

### 12.2 当前依赖与调用链

| 层面 | 已核实现状 | 对移除的影响 |
| --- | --- | --- |
| Dart 依赖 | `pubspec.yaml` 直接依赖 `flutter_js: ^0.8.7`，lockfile 当前解析为 0.8.7 | 最终同时移除依赖和锁定条目 |
| 生产导入 | 只有 `lib/common/javascript.dart` 直接导入 `flutter_js` | 原生引擎隔离较好，不需要全项目替换 JS 调用 |
| 实际构建 | `SetupAction` 在 `handleEvaluate(scriptContent, rawConfig)` 中执行脚本，结果进入 profile 构建 | 必须保持失败即中止构建，不能 fail-open |
| outbounds 预览 | `scriptOutbounds` 在 `evaluateOutbounds(content, config)` 中执行脚本，再提取 MATCH/outbounds | 不能只迁移实际构建而遗漏预览 |
| Core 依赖 | 两条生产链路在执行脚本前都已通过 Core `config.read` 取得配置 | 新方法不增加 VPN、TUN 或 listener 启动要求；Core 不可用时仍按现有构建/预览失败处理 |
| Android 引擎 | `QuickJsRuntime2` 每次创建 Runtime，执行上限为 10 秒、256 MiB | 这两个值是 profile 迁移的兼容基线，不与 HTTP Session 的小型实验限制混用 |
| host 测试引擎 | 非 Android 的 `getJavascriptRuntime(xhr: false)` 使用 JavaScriptCore | 现有 host 真实引擎测试通过不等于 Android QuickJS 行为通过，迁移后必须改测目标引擎 |
| 测试接缝 | `scriptEvaluator` 已隔离真实引擎和 wrapper mock | 保留该注入缝，避免 provider/UI 测试依赖原生 Core |
| Android 构建 | JitPack repository、compileSdk 34 反射覆盖和 legacy Kotlin 属性注释均与 `flutter_js` 有关 | 只能在依赖移除后逐项验证清理，不能顺带删除其他插件仍需要的设置 |
| 其他依赖 | `ffi` 仍被更新检查等代码使用；`android.newDsl=false` 仍由 `file_picker`/`android_file_picker` 需要 | 两者均不属于本次删除范围 |

当前 Android-only 分支不恢复 Windows/Linux/macOS runner。生成 registrant 中的历史桌面插件引用不扩大本次移除范围；实施时只处理当前 Android 构建实际使用的依赖与文件。

### 12.3 推荐目标结构与 `profile.evaluate` 契约

新增独立 Core 方法，不把 profile 转换伪装成 HTTP generic，也不经过 `$done`：

```text
handleEvaluate / evaluateOutbounds
  -> 可替换的 scriptEvaluator 测试接缝
  -> CoreHandlerInterface 的强类型 profile 脚本方法
  -> profile.evaluate
  -> 独立 QuickJS Runtime/Context
  -> 配置 Object 或结构化错误
```

Core 调用参数与结果直接使用结构化 JSON 值：

```json
{
  "script": "function main(config) { return config; }",
  "config": {"mode": "rule"}
}
```

成功时 `result` 就是转换后的配置 Object，不再把配置 JSON 字符串嵌入 `arguments` 或 `result`。Dart 侧的 `scriptEvaluator` 接缝保留，但其默认实现和输入输出改为结构化 Map；现有 mock 测试只调整数据类型，继续覆盖 wrapper 与下游行为，不调用原生引擎。

具体约束：

- `script` 必须是字符串，`config` 必须是 JSON Object；参数缺字段或类型错误在创建 Runtime 前拒绝。
- `handleEvaluate` 和 `evaluateOutbounds` 当前为 `proxy-providers` 补空 Map 的行为继续由 Dart wrapper 负责，避免把 profile 业务默认值塞入通用 JS Runtime。
- Core 内部仍通过 `JSON.parse` 的等价语义构造 JS 配置，通过 `JSON.stringify` 的等价语义序列化返回值，再解码并校验为 Go/Object 结果；不能用各语言对 Map、整数或特殊 JS 值的隐式转换替代这套边界。
- 大响应沿用 Core 现有超过 1 MiB 的 spill 机制。大参数仍会产生 Dart、Android channel、Go 和 JS 的配置副本，必须在真机上测量，不能因支持 spill 就宣称没有峰值内存成本。
- 错误只走 CoreMethodResponse 的 `error`，至少能区分源码/入口错误、执行异常、Promise 结果、超时、内存上限和非 Object 返回值；Dart wrapper 继续转为 `MessageException`，不把错误文本当作有效配置。

### 12.4 必须保持的 profile 脚本语义

| 项目 | 目标语义 |
| --- | --- |
| 脚本形式 | 顶层声明 `main(config)`；同时接受函数声明和词法 arrow function |
| 调用次数 | 每次 `profile.evaluate` 创建全新 Runtime，顶层源码求值一次，`main` 恰好调用一次 |
| 输入 | 每次从配置 JSON 构造独立 JS Object；脚本修改不影响调用方原始 Map |
| Promise | `main` 返回 Promise 时立即拒绝，包括已经 resolve 的 Promise；不等待异步转换 |
| 空返回 | 返回 `undefined` 或 `null` 时保留输入配置 |
| 其他返回 | 经 JSON 序列化后必须是配置 Object；Array、字符串、数字、布尔值、循环引用和 BigInt 等按现有边界失败 |
| 异常 | 顶层异常、缺少 `main`、执行异常、超时和资源超限都使本次 profile 构建或预览失败 |
| console | 提供有界、安全格式化的 console；日志调用及其格式化不得让正常脚本失败 |
| 宿主能力 | bare Context，只注入受限 console；不注入 `$httpClient`、存储、通知、timer、Scheduler、Rewrite 或 `$done` |
| 错误策略 | 不使用 HTTP Rewrite 的 fail-open；任何脚本失败都不能悄悄套用原始配置 |

`undefined`/`null` 的保留语义只适用于 `main` 的返回值，不允许把脚本异常也解释为“不修改”。结果比较应解码后比较配置内容，不依赖 JSON 键顺序或格式化空白。

### 12.5 生命周期、并发与资源边界

- 每次执行独立创建并销毁 Runtime/Context；固定 owner 完成创建、求值、中断处理和销毁，禁止跨 goroutine 或跨线程直接使用 JSValue。
- profile 转换没有异步任务语义，不运行 HTTP Rewrite 的 timer、网络回调或异步事件队列；返回 Promise 直接报错。
- 10 秒 deadline 必须由 Core 内的 QuickJS interrupt 执行。Dart Future 或 Core RPC 超时只能作为外层保护，不能单独停止无限循环。
- 256 MiB 是现有 Android JS Runtime 的兼容初值，另行设置经测试的栈上限。该上限不覆盖 Go 配置、JSON 编解码、gomobile/channel 副本和 spill 文件缓冲，验收必须同时观察进程 RSS。
- Core method dispatch 会让不同调用落在不同 goroutine。profile 转换初期使用独立串行执行器，排队有界并支持调用取消；不得持有全局配置锁执行 JS，也不得允许多个 256 MiB Runtime 无界并存。
- 串行只限制 profile 转换，不与 HTTP Rewrite Session 共用一把全局锁。排队与执行状态需要可诊断，避免预览调用无界阻塞实际构建。
- Core 关闭或方法所属生命周期结束时取消在途执行并完成销毁；正常 profile 转换仍由 Flutter 调用，迁移引擎本身不增加 Flutter detach 后运行 profile 脚本的能力。
- 当前两条调用链已经要求 Core 初始化并可调用 `config.read`，所以 `profile.evaluate` 不新增服务运行依赖；绕过正常初始化直接调用仍应得到明确的 Core unavailable 错误。

### 12.6 移除路径的方案对比

| 方案 | 收益 | 必要条件或代价 | 结论 |
| --- | --- | --- | --- |
| Core QuickJS-NG 统一引擎 | 删除 Flutter 插件和一套重复 Runtime；Android 与 HTTP Rewrite 使用同一现代 JS 实现；统一安全更新和资源控制 | 先交付窄 cgo 层与 `profile.evaluate`；验证全部现代语法、正则、异常、内存和 ABI | **推荐** |
| Core Sobek 统一引擎 | 纯 Go，接入和中断较简单，可与 Rewrite 共用实现 | 当前 fixture 中 arrow、spread、optional chaining、nullish、`Object.fromEntries`、命名捕获/lookbehind 必须逐项通过；还须提供可接受且可验证的内存边界 | **条件备选，不得降低门禁** |
| 另写 Dart FFI QuickJS | 可以删除 `flutter_js`，保留 Dart 调用形式 | 仍需维护 Flutter native 构建、FFI 生命周期和第二套引擎，无法满足 Rewrite 的 Core 独立执行 | 不推荐 |
| 暂时保留 `flutter_js` | profile 行为零迁移风险，作为明确回退 | 两套 JS Runtime、JitPack 和 Gradle workaround 继续存在 | 迁移未通过时的安全回退，不是最终推荐 |

### 12.7 测试迁移与通过门禁

1. **目标引擎单元测试：**把 `evaluate_script_test.dart` 的真实引擎用例迁移到 QuickJS Go/cgo 测试，保留 arrow entry、undefined/null、异常、Map/Set、spread、optional chaining、nullish、`Object.fromEntries`、lookbehind、完整 fixture 和 console；另补 Promise、非法返回、无限循环和内存上限。
2. **Android 真实测试：**至少在 arm64 真机或等价设备环境加载实际 `libclash.so` 执行同一组 fixture。host JavaScriptCore 结果不得再作为 Android QuickJS 兼容证据，host cgo 测试也不能替代 Android 链接与生命周期验证。
3. **协议测试：**为 `profile.evaluate` 增加 Dart/Go wire name、结构化参数/结果、错误 envelope、大结果 spill、Core unavailable 和非法参数测试；保持现有 Core envelope 不双重编码。
4. **Dart wrapper 与下游测试：**保留 `scriptEvaluator` mock 接缝，继续验证 `proxy-providers` 默认值、错误转 `MessageException`、非 Object 拒绝、实际 profile 构建以及 MATCH/outbounds 预览。provider/UI mock 不应启动 QuickJS。
5. **资源与压力测试：**验证无限循环可中断、超限可报错、Runtime 可重复销毁、串行队列有界、取消后不残留任务；重复执行完整 fixture，观察 JS Heap 和进程 RSS，而不是只验证返回值。
6. **构建门禁：**QuickJS-NG 必须覆盖当前 gomobile 的 android/arm、android/arm64、android/amd64。先在 arm64 完成行为验证，再构建全部 ABI；记录各 ABI 的 APK/AAB、`libclash.so` 和移除前后插件 native 库的净变化。
7. **回归门禁：**切换默认实现后重跑 profile 相关 Flutter 测试和 Android 集成测试。任何现有 fixture 不通过都阻止删除依赖，不允许改写期望值来掩盖语义回退。

### 12.8 分阶段切换与构建清理

1. 在阶段 A 中先完成 QuickJS 窄接口和引擎级 fixture，再把 `profile.evaluate` 作为首个真实业务验证；此阶段保留现有默认 `scriptEvaluator`。
2. 新方法通过 Go/host 与 Android arm64 门禁后，接入 Core 强类型方法和结构化 Dart evaluator，再执行全部 ABI、profile 构建及预览回归。
3. 只有全部门禁通过后才切换默认实现。切换与依赖删除分成可独立回退的步骤，不长期保留运行时双引擎选择或静默 fallback。
4. 删除 `flutter_js` import、pubspec 依赖和 lockfile 条目；随后运行依赖解析与 Android 构建，证明没有传递依赖仍需要它。
5. JitPack repository 只有在全项目依赖扫描和干净构建证明无其他使用者后删除；compileSdk 反射覆盖也必须以同样方式证明只服务 `flutter_js` 后删除。
6. `android.builtInKotlin=false` 是否可删由移除后的实际构建决定；`android.newDsl=false` 继续保留给 `android_file_picker`，`ffi` 继续保留给其他业务。
7. 实施时同步修正 `.agents/architecture.md` 中仍描述已移除 Rust `evaluate_script` 的 Profile Script Engine 段落，并更新测试说明。QuickJS cgo 落地还需显式修订 `.agents/rules.md` 的 Core 无 cgo 约束，用 build tag/无 cgo stub 维持现有 `CGO_ENABLED=0` 检查，同时新增真实 cgo 与 Android 构建门禁。

### 12.9 收益、限制与回退

- 主要收益是消除两套 JS 引擎和 Flutter 插件维护面，统一语法兼容、安全修复、超时和资源审计，并去掉经证明不再需要的 JitPack/Gradle workaround。
- QuickJS-NG 会进入 Core 的 `libclash.so`，因此 **APK/AAB 体积不保证下降**；必须按 ABI 比较移除插件 native 库与新增 Core 代码后的净结果。
- 原生内存破坏风险不会消失，而是从插件转移并集中到一个需要严格审计的 Core cgo 边界。配置跨 Core 往返还可能增加大 profile 的复制和峰值 RSS。
- 迁移失败时保留当前 `flutter_js` 默认实现；切换后发现回归则回退默认 evaluator 和对应依赖变更。不得通过异步等待 Promise、放宽 Object 校验、忽略异常或取消资源限制来制造“迁移通过”。

## 13. 风险

| 风险 | 影响 | 缓解 |
| --- | --- | --- |
| QuickJS cgo 原生缺陷 | 可能导致整个 Android App 崩溃或内存破坏 | 固定版本、窄接口、最小权限、模糊/压力测试、可回退 Sobek |
| Go binding 生命周期错误 | use-after-free、跨线程访问、泄漏 | 不直接采用自报非生产可用的绑定；固定 owner、统一释放、审计所有错误路径 |
| 兼容声明过大 | 用户脚本静默失效 | 只声明明确子集；逐条诊断；真实样本门禁 |
| 正则语义差异 | 匹配或替换与来源软件不同 | regexp2 超时＋兼容样本；不支持特性显式报告 |
| Body 截断回写 | 数据损坏，比脚本失败更严重 | raw prefix＋剩余流；完整 raw 快照；字节一致测试 |
| framing/编码不一致 | 客户端挂起、解析错误或缓存污染 | 统一写回校验；重算长度；删除失效摘要；特殊协议跳过 |
| JS/JQ/异步资源耗尽 | 回源尾延迟、RSS/CPU 上升、任务泄漏 | 总 deadline、内存/栈/Body/输出/队列/timer/并发上限；Runtime 隔离；统一取消 |
| 子请求递归或 SSRF | 请求风暴、访问回环/内网、敏感数据外发 | 子请求绕过 Rewrite、请求数/重定向上限、策略白名单、授权提示；私有地址策略待确认 |
| 网络回调跨线程 | QuickJS 崩溃、use-after-free | 固定 owner；Go 只投递有界事件；取消后释放且拒绝迟到回调 |
| cron/event 风暴 | 重复执行、电量和网络消耗 | Core-only、missed 不补跑、同脚本不重叠、network 去抖、generation ID |
| 全局存储越权/损坏 | 模块互相覆盖或清空、隐私泄露、数据丢失 | 明确全局共享授权、容量和频率限制、串行原子写、损坏隔离；不宣称加密 |
| 同步存储 I/O 超限时仍阻塞 | Session 超过硬 deadline、owner 被占用 | 小值与写频率限制；承认 interrupt 限制；真机测量，不虚构可强停 I/O |
| 原生通知与 JNI 错误 | 通知循环、权限异常导致进程崩溃 | 独立 channel、notification event 禁止 post、回调返回 error、权限拒绝受控处理 |
| 日志泄露敏感数据 | 认证或隐私泄露 | 默认结构化元数据，不记录 Body/认证 Header/完整查询/存储值/通知正文 |
| 热更新竞争 | 同一请求混用新旧规则、旧任务进入新配置、数据竞争 | Exchange/Session 固定快照；原子替换；schedule generation；race 测试 |
| 脚本授权缺失 | 远程模块获得网络、存储、通知等不应有能力 | 完整能力授权门槛未落地前不发布任何脚本执行 |
| profile 引擎迁移回归 | 配置被错误转换、原始配置被误套用或 outbounds 预览与构建不一致 | 保持同步 `main` 契约和失败中止；真实 QuickJS/Android fixture；两条调用链共同验收 |
| Core 引入 cgo 与现有工程约束冲突 | 现有无 cgo vet/build 门禁失效，NDK 问题扩散到 host 开发 | 实施时显式修订工程规则；build tag/无 cgo stub 保留原检查，新增真实 cgo 与 Android 测试 |

## 14. 待确认问题

这些问题不阻碍本文形成推荐设计，但会影响最终实现验收：

1. **失败回滚粒度：**本文推荐“只回滚失败动作，保留此前成功 Rewrite”。是否接受，还是任一 Script/JQ 失败都恢复整个 Exchange 的最初内容？
2. **资源初值：**Body 1 MiB、JS Heap 16 MiB、各类 Session 超时、子请求数、timer 数、存储容量、通知速率和并发是否只作为基准实验值？最终默认值应在真机测量后确认。
3. **目标样本：**是否有必须优先支持的 Surge 模块或脚本样本？有样本才能收敛 `$done`、正则、现代 JS、异步网络和非 HTTP 触发的实际支持子集。
4. **Surge 普通 reject 的连接表现：**本文只确定其不是 `reject-200`，不虚构状态码；实现前需用官方行为用例锁定，否则该规则只解析、不执行。
5. **额外 Mock 类型：**map-local、request-body-mock、echo-response、analyze-echo-response 和其他图片/JSON/视频拒绝类型不自动进入本期，仅在用户明确纳入后扩展。
6. **脚本子请求的私有地址策略：**目前仅明确 HTTP/HTTPS、Core 路由、防递归和容量限制。是否默认禁止 loopback、链路本地和私网地址，或允许授权模块访问内网，需要确认；不能把它留成隐式安全假设。
7. **cron 错过与重叠：**本文推荐 Core 运行期间错过不补跑、同一脚本重叠时跳过新实例。是否接受这两个语义，还是需要记录后补跑一次，需要在实现验收前确认。

## 15. 参考资料

### 项目文件

- `core/mitm_tunnel.go`
- `core/mitm/rules.go`
- `core/mitm_methods.go`
- `core/lib.go`
- `core/mobile/mobile.go`
- `core/connection.go`
- `core/timezone/timezone_android.go`
- `lib/common/javascript.dart`
- `lib/providers/actions/setup.dart`
- `lib/providers/state/profile.dart`
- `lib/core/interface.dart`
- `core/method.go`
- `core/protocol.go`
- `test/common/javascript_test.dart`
- `test/common/evaluate_script_test.dart`
- `pubspec.yaml`
- `android/settings.gradle.kts`
- `android/build.gradle.kts`
- `android/gradle.properties`
- `lib/common/mitm_module.dart`
- `lib/common/loon_rewrite.dart`
- `docs/mitm-http2-capture.md`
- `.agents/architecture.md`

### JS 引擎与 JQ

- [QuickJS 官方文档](https://bellard.org/quickjs/quickjs.html)
- [QuickJS-NG C API](https://quickjs-ng.github.io/quickjs/developer-guide/intro/)
- [QuickJS-NG 与官方 QuickJS 的差异](https://quickjs-ng.github.io/quickjs/diff/)
- [buke/quickjs-go](https://github.com/buke/quickjs-go)
- [Sobek](https://github.com/grafana/sobek)
- [Sobek Go 文档](https://pkg.go.dev/github.com/grafana/sobek)
- [goja](https://github.com/dop251/goja)
- [flutter_js](https://pub.dev/packages/flutter_js)
- [gojq](https://github.com/itchyny/gojq)
- [gojq Go 文档](https://pkg.go.dev/github.com/itchyny/gojq)

### Surge 官方文档

- [HTTP Overview](https://manual.nssurge.com/http/overview.html)
- [URL Rewrite](https://manual.nssurge.com/http/url-rewrite.html)
- [Header Rewrite](https://manual.nssurge.com/http/header-rewrite.html)
- [Body Rewrite](https://manual.nssurge.com/http/body-rewrite.html)
- [Scripting Overview](https://manual.nssurge.com/scripting/overview.html)
- [HTTP Request Script](https://manual.nssurge.com/scripting/http-request.html)
- [HTTP Response Script](https://manual.nssurge.com/scripting/http-response.html)
- [Scripting API](https://manual.nssurge.com/scripting/api.html)
- [Cron Script](https://manual.nssurge.com/scripting/cron.html)
- [Event Script](https://manual.nssurge.com/scripting/event.html)
- [Generic Script](https://manual.nssurge.com/scripting/generic.html)

### Loon 官方文档

- [Rewrite](https://loon0x00.github.io/docs/Rewrite/)
- [新版 Rewrite](https://loon0x00.github.io/docs/Rewrite/rewrite_v2/)
- [Script](https://loon0x00.github.io/docs/Script/)
- [新版 Script](https://loon0x00.github.io/docs/Script/script_v2/)
- [Script API](https://loon0x00.github.io/docs/Script/script_api/)

### Quantumult X 官方维护仓库

- [当前 sample.conf](https://raw.githubusercontent.com/crossutility/Quantumult-X/master/sample.conf)
- [官方 Task/脚本 API 样例](https://raw.githubusercontent.com/crossutility/Quantumult-X/master/sample-task.js)
- [Rewrite 说明](https://raw.githubusercontent.com/crossutility/Quantumult-X/master/rewrite.md)
- [Rewrite Response Script 样例](https://raw.githubusercontent.com/crossutility/Quantumult-X/master/sample-rewrite-with-script.js)
- [Response Header Script 样例](https://raw.githubusercontent.com/crossutility/Quantumult-X/master/sample-rewrite-response-header.js)

### HTTP 与 Go

- [RFC 9110：HTTP Semantics](https://www.rfc-editor.org/rfc/rfc9110.html)
- [Go net/http 文档](https://pkg.go.dev/net/http)
