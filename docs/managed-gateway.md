# Managed Gateway 与 React 控制台

## 模式与初始化

`app.mode` 默认为 `full`。完整模式必须使用 PostgreSQL，缺少迁移、授权、bootstrap 或数据库不可用都会 fail closed，绝不自动降为静态模式。

升级顺序：备份与恢复演练 → 独立 migration job `up` → 本版 `deploy/dev-grants.sql` 等价授权 → `route-mind bootstrap -conf operator.yaml` → `route-mind serve -conf operator.yaml`。bootstrap 在一个事务中导入初始路由、默认租户/项目和既有 principal/Key digest；重复相同导入幂等，冲突明确拒绝。它不是同步配置命令，不能重建已撤销 Key。服务启动不重新导入。

`serve` 在 full 模式不再读取旧 YAML 的推理 Key 环境变量；可在完成导入后从运行环境移除它们。Provider 和启用管理时的管理员凭据仍需存在。Go 内部 `config.Load` 用于导入校验，`config.LoadServing` 用于运行。`app.mode: gateway` 是明确选择的静态直连模式：不读取数据库秘密，不提供动态控制台、auto、原生 Run、持久预算或账本；静态推理 Key 仍必需。

## 启用管理与资产构建

本地演示可在 `configs/config.yaml` 添加：

```yaml
app:
  mode: full
admin:
  enabled: true
  origin: http://127.0.0.1:8000
  key_env: ROUTE_MIND_ADMIN_KEY
  allow_insecure_local: true
  session_seconds: 28800
  idle_seconds: 1800
retention:
  detail_days: 30
  audit_days: 90
```

使用独立随机管理员凭据（至少 32 字符，例如 `openssl rand -hex 32`），不要复用推理或 Provider Key。不要在命令行、URL、工单、日志或 JS 构建变量中放秘密。生产设置精确 `https://` canonical origin 和 `APP_ENV=production`，禁止 loopback 开发例外。

需要 Node 24.14.1 / npm 11.11.0：

```sh
make frontend-install  # 唯一锁文件，禁用依赖 lifecycle scripts
make frontend-check contracts-check
make build             # 前端 → console tag → Go embed，生产无 Node 进程
# 或 make build-go：无 Node 的库/迁移开发构建，控制台明确返回未构建
```

访问 `/admin/`。管理 API 为 `/admin/api/v1/`，与推理认证独立。首次可使用管理员凭据换取服务端 opaque session。激活首位平台管理员后改用个人登录名和密码。原环境凭据仍用于会话代次校验。详见[成员、权限和用量分析](production.md)。Cookie 为 HttpOnly、SameSite Strict、生产 Secure、host-only；变更必须同时满足精确 Origin 和内存中的 CSRF。退出撤销会话，浏览器不使用 localStorage 存认证材料。SPA fallback 不覆盖管理 API。端点、密钥引用和资源注册表只能由操作员提供，浏览器不能自定义 URL 或读取任意环境变量。

注册表是操作员审核的端点 allowlist，不是任意 URL 代理。外部连接要求 HTTPS/TLS 校验，禁止自动跟随重定向；明文仅允许显式 loopback mock。部署方还必须在网络出口和 DNS 层限制这些 Provider 目的地，隔离云元数据和内部管理网段。本版没有内置 DNS pinning 或通用 IP 网段过滤器，不能将操作员配置的任意 HTTPS 主机自动视为经过网络隔离；需要内网 Provider 时应在部署策略中单独授权。

## 管理工作流

- 租户、项目、主体、Key 与实时政策独立事务更新，带 CAS 和审计。权限取上级交集；`null` 继承，`[]` 拒绝全部。至少一层必须明确授权模型和 Provider，否则没有可用路由。
- Key 只在创建/轮换时展示一次；仅存 digest。轮换默认新旧重叠，迁移后单独撤销旧 Key；不会重置上层预算。有效期最长 366 天。入口和每个新 dispatch 都重新核对动态权限；已发出的外部调用不能撤回。
- 模型页把逻辑 alias、多 Deployment、能力、价格和显式 fallback 保存为**草稿**。配置页保存 JSON、验证、确认发布；高级完整 Document 编辑同样可修改模型/Deployment/价格。已发布版本不可变，回滚创建新版本而非改写历史。
- 管理 API 也提供 `PUT /models/{id}`、`PUT /deployments/{id}`、`PUT /prices/{deployment-id}` 的草稿定点修改：必须提交 `revision_id` 和 expected `version`；分别带 `model`、`model_id + deployment`、`model_id + price`（`null` 清除价格）。响应为更新后的 draft，仍需 whole-document validation/publication；不会直接改 live 路由。删除/多资源原子编辑使用配置修订的完整 Document PUT。精确 DTO 见 OpenAPI。
- 发布 CAS 与草稿 CAS 是两个版本。desired 不等于 applied；副本每 5 秒报告已加载版本，页面每 5 秒刷新。新推理请求直接读取 PostgreSQL publication pointer，不能因轮询滞后静默使用旧配置。
- 页面不发付费健康探测。数据库故障、版本无法加载、关键许可或归账不确定都阻断新的上游调用。

## 多 Deployment 和共享资源

操作员注册连接时可指定 `resource`，省略为 Provider ID。多个连接可共享同一池：

```yaml
providers:
  - {id: account-a, resource: shared-account, format: openai, base_url: https://provider.example/v1, key_env: PROVIDER_A_KEY}
  - {id: account-b, resource: shared-account, format: openai, base_url: https://provider.example/v1, key_env: PROVIDER_B_KEY}
```

Deployment 必须引用注册连接及其绑定池，不能拆分 Deployment 放大容量。相同池使用统一 `gateway.provider_concurrent` 上限；本版不是独立逐池容量配置。熔断按稳定 Deployment/Provider/upstream 绑定隔离。

同一 alias 先按 priority，再按版本化加权 rendezvous 排序；请求可信 ID、调用序号、alias 和配置 revision 参与种子。重试和 failover 共用 `1 + retries` 的真实 dispatch 上限；候选扫描有界。流出任何事件后不重试。实际 Acquire 控制错误、权限、预算、存储或 CAS 错误终止，不用下一个渠道绕过。跨模型 fallback 只有显式配置才启用，仍受所有能力与权限约束；对外 model 保持请求 alias。

Deployment ID 的 Provider/upstream/resource 绑定不可原地更改，需创建新 ID。在线添加引用现有连接的 Deployment 不改变资源 epoch。权重/价格不进入 Redis 基础设施策略摘要。重试配置变化不改变资源 epoch，但本版需重启使新的重试上限生效。

## 资源/Redis v2 升级：停机切换，不双 namespace 分流

Provider 端点、连接/池绑定、基础设施容量、租约参数或协议变更需要以下操作员流程。绝不能让新旧 Redis namespace 同时承载推理流量，也不能删除 budget/accounts/holds 来“重置”协调。

1. 在配置页确认「排空准入」，记录状态 CAS 和旧 resource epoch。
2. 等待在途请求结束，停止**所有**旧副本并禁止自动拉起。确认旧流量为零，等待旧最大租约 TTL 和请求 deadline；未知调用不能被重放或当作免费。
3. 修改操作员 YAML。Redis v1/v2 或策略摘要不同会明确拒绝复用旧 namespace；只在旧副本已停止后选用新的唯一 namespace。不要 FLUSHDB，也不要覆盖旧 policy key。旧租约到期，旧 namespace 清理另按归属审核。
4. 使用本版二进制执行离线安装：

```sh
bin/route-mind install-resources -conf /operator/next.yaml \
  -expected-state "$DRAINED_STATE_CAS" -expected-epoch "$OLD_RESOURCE_EPOCH" \
  -ack-old-stopped
```

命令校验 drained/CAS/旧 epoch，拒绝最近 30 秒仍有 heartbeat、running request 或 prepared/dispatched attempt 的状态；先有界回收已超 deadline 的 durable intent，不重放调用、不释放 unknown hold。必要时等到到期后重试。新注册表必须仍能验证当前发布 Document（删除旧连接前，先在线发布不引用它的路由）。安装仅更改 resource epoch 并追加审计，保持排空、路由历史、身份、消耗与未知预留。

5. 启动全部新副本，检查 readiness、配置页 resource epoch/applied/error；旧 epoch 副本继续 fail closed。确认一致后在配置页恢复准入。

`-ack-old-stopped` 是操作员对进程与网络现实的确认，心跳和数据库不能证明一个被暂停的进程永久退出。必须由部署编排停止旧进程；数据库 fence 是额外保护，不是编排替代品。不要在故障中通过换 namespace 绕过仍活跃的限制。

## 额度、价格与不确定用量

业务限额的唯一权威是 PostgreSQL。UTC 固定分钟：入口 request RPM 每请求一次，上游 attempt RPM/TPM 包括 decision、work、respond、重试、切换及 embedding。Redis token bucket 是额外基础设施保护，不声称和数据库共同精确实现同一业务限额。

每层 `0` 表示该层未设置上限，不能越过父层。降低预算保留既有消耗/预留。自然月金额窗口、整数 USD micros、按百万 token 价格和向上取整；价格带版本。token estimator 与金额预算均是保守估算，不是供应商账单、精确 tokenizer 或绝对扣款保证。实际 usage 超预留仍完整记账并限制后续准入。

默认估算器为 `utf8-bytes-plus-framing-v1`（输入 bytes + 64，输出按最大输出 tokens）。Go 嵌入应用可通过 `postgres.ManagedOptions{Estimator: ...}` 注入 `llm.TokenEstimator`，只接收 content-free attempt 元数据；必须有界、确定、线程安全，并在所有副本使用一致版本。输出估算不得低于本次最大输出上限，非法估算在访问存储前拒绝；输入/输出估值和版本随 prepared 证据保存。该扩展不是浏览器可配置的任意代码，也不把估算变成精确账单。

缺失价格是 **unpriced**，不是免费；有金额限额且没有可用价格时不派发。演示价格有明确 demo 标志，不证明生产成本收益。未知 usage 保留保守预留，跨窗口不自动退款；旧月未决金额参与新月准入计算，不能靠月切换重新获得这部分预算。配额页显示当前层 used/reserved 与跨月未决金额的读取时快照，上级及模型细分账户仍独立约束。请求页可查看 attempt 原始观测/账本事件，并以 expected version、已验证 token 和非空证据原因确认对账；不重放模型。原始记录与修正审计保留。

## 元数据、内容与保留

- 请求/attempt/ledger/audit 默认不保存 prompt、模型回答或工具参数。元数据含租户/项目/主体/Key ID、Run/operation ID、路由、状态、耗时、usage、价格、费用、相关 ID。
- **原生 Run 不同**：为恢复执行确实保存输入、观察及工具 journal，默认终态保留 24 小时；不要把“账本无内容”解读为所有存储无内容。
- 默认已结清明细 30 天，管理审计 90 天，支持 1–3650 天。维护进程每秒尝试一个有界批次。归档与纠账按请求、调用的顺序加锁，在新快照中复查队列、状态和时间条件。先在事务内汇总到 UTC 日，再删除已解决的 ledger、reservation、hold、attempt 和 request。usage 查询将实时与日汇总置于同一 repeatable-read 快照，不重复计算。
- 用量 API/概览按 UTC 整日统计，查询时间范围向外取整，响应 `from/to` 是实际范围。不能把历史日汇总当作精确小时或部分日数据。
- unknown、未结清 hold、必要核对证据和 enforcement account 不按明细 TTL 删除；Run DELETE 不删除账本。日汇总保留 24 个月，备份另有部署方保留规则。长期未决项需操作员定期对账，不可通过 TTL 擦除。

## 可观测性

默认 `/metrics` 需要推理认证。设置 `METRICS_ADDRESS` 后改用单独的 Bearer 认证端口。指标提供有限 model/deployment/phase/error 标签、attempt duration/TTFT 直方图、输出 token/耗时、取消及流中断；`route_mind_dispatch_rejections_total` 单独统计派发前的容量、协调、业务 429 和熔断拒绝，不增加真实 attempt 数或耗时样本。全部候选熔断、尚未选中部署时用 `deployment="__none__"`。标签组合共享 256 个正常组合与 overflow bucket，无 request ID 或内容标签。已有全局/Redis 许可拒绝计数同时保留。

内置 `upstream_span` 结构化日志包含服务端 trace/span/request/attempt ID、路由、阶段、错误码、耗时、可信 usage 状态和经限制的 upstream request ID。向上游发送 W3C `traceparent`；不信任任意入站 trace header，不记录内容、Authorization、cookie 或 DSN。设置 `OTEL_EXPORTER_OTLP_ENDPOINT` 可开启批量 OTLP/HTTP 导出。按部署需要将日志收集到可信系统并配置访问控制/保留；不要把内容塞入 trace 属性。

## 验证

```sh
make frontend-install frontend-check contracts-check check
make integration-all      # 显式 TEST_DATABASE_URL / TEST_REDIS_URL
make smoke               # 本机 mock、真实二进制与进程重启
make coordination-smoke  # 两进程、Redis 故障/强杀/TTL
npm --prefix web exec playwright -- install chromium
make browser             # 真实 Go/PG/mock + Chromium，非 admin API mock
```

测试库名必须 `_test`；fixture 创建随机 schema 并验证所有权后清理。Python smoke 只能通过 Go fixture 使用这些 schema，Redis smoke 只清理有自己标记的随机 namespace。默认测试从不发真实付费模型请求。
