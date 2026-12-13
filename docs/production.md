# 多租户部署与容量验证

## 测试结果与验收边界

容量按 100 万注册账号设计。单区域集群的目标是每秒 1,000 个入口推理请求、约 1,250 次上游调用、同时 10,000 条 SSE，且 30% 的请求落在同一租户。计划的网关额外延迟 P95 / P99 为 50 / 150 ms，服务端错误率低于 0.1%，可用性 99.95%，分析延迟不超过 60 秒。

2026 年 12 月 13 日在一台开发机上用两个网关实例、PostgreSQL 16、Redis 7、ClickHouse 25.8 和本地模拟上游进行短测。库中生成了 100 万个账号、对应的成员身份和个人 Key。两个实例共享进程和数据库，未接入生产流量。收尾复测的数据生成、测试和清理共耗时约 99 秒。

| 启用模拟价格、热点月预算与分析投递后的结果 | 实测 |
| --- | --- |
| 到达率与发压时长 | 150 请求/秒，30 秒 |
| 总请求 / 热点租户 / 失败 | 4,500 / 1,350 / 0 |
| 流式响应持续时间 / 峰值 SSE | 12.5 秒 / 1,632 |
| 网关收到请求至 SSE 响应头 P95 / P99 | 530 / 1,045 ms |
| 计划发出至客户端收到响应头 P95 / P99 | 531 / 1,046 ms |
| 网关处理耗时 ≤ 50 ms | 1,830 / 4,500（40.67%） |
| 网关处理耗时 ≤ 150 ms | 3,368 / 4,500（74.84%） |
| 已结算 / 上游调用 | 5,625 / 5,625 |
| 热点租户费用 / 剩余预留 | 29,332 / 0 微美元 |
| ClickHouse 请求 / 成功 / 调用 / 总费用 | 4,500 / 4,500 / 5,625 / 97,650 微美元 |
| 隔离事件 | 0 |
| 最后一个响应完成至待投递队列清空 | 512 ms |

压测直接汇总每个网关的 `route_mind_gateway_processing_seconds` 直方图。50 ms 和 150 ms 两个桶分别应覆盖至少 95% 和 99% 的请求，**本次均未达标**。SSE 首部耗时包括模拟上游处理，单独列出。末批清空耗时不能替代持续延迟分位数。

调优过程中，早期的百万账号测试曾有 526 个失败请求。在 10 万账号的诊断测试中，仅 4,500 个请求就使分钟余额表顺序读取约 3.48 亿行。计费改为同一事务中批量按主键读写后，百万账号复测恢复到零失败。随后将逐条投递与范围报表的执行路径分开，调用事件按请求 ID 查出分区时间再定位请求，跨月调用也沿用请求所属项目。在两轮百万账号测试的 PostgreSQL 统计采样中，请求分区顺序读取行数从约 1,222 万降至约 6,200。采样计数受统计刷新时机影响。

上一轮相同负载下，50 ms 和 150 ms 以内的请求占比分别为 50.73% 和 85.13%。同机多次运行的延迟波动很大。曾在零失败的情况下测到 3,693 ms 的网关至 SSE 响应头 P95，同时采样到 WAL 写入等待。应单独监测数据库磁盘延迟、检查点耗时、连接池等待、投递积压和业务延迟。当前未完成 1,000 RPS、万连接、24 小时稳定性、双倍突发、多节点故障切换或灾备恢复验收。部署前应按业务请求体大小、实际模型响应时间与预算分布重新测量。

## 从本地管理台开始

按 [README](../README.md) 启动 PostgreSQL、执行迁移和授权、新库初始化、安装前端依赖。用 `make build` 构建嵌入 React 的网关。在 `configs/config.yaml` 的本地副本中取消 `admin` 块的注释。给 `ROUTE_MIND_ADMIN_KEY` 配置独立随机值，至少 32 字符。以 `make mock` 启动模拟上游，用 `bin/route-mind serve -conf <配置路径>` 启动网关。

1. 在 [本地控制台](http://127.0.0.1:8000/admin/) 留空登录名，输入初始管理员凭据。进入「成员与权限」，设置首位平台管理员，通过安全渠道交付激活码。
2. 在登录页选择「激活账号或重置密码」。激活码有效期 24 小时，只能使用一次，密码要求 12 至 256 字节。密码使用 Argon2id 和独立盐。首次激活后旧引导会话失效，保留环境凭据用于会话代次校验。
3. 使用账号密码登录。创建用户组，选择角色、模型别名和 Provider，按需启用 Agent。模型与 Provider 分别有「继承上级」「拒绝全部」「指定列表」三种状态。指定列表不能为空。至少有一层需指定模型和 Provider。演示配置可填 `small,strong` 和 `mock-openai,mock-anthropic`。
4. 选择用户组批量邀请成员，每行填写 `登录名,姓名`，每批最多 100 行。已激活普通账号直接加入新组。平台管理员可以停用账号、撤销会话、重置密码。重置后旧密码立即失效，完成激活前个人推理也不可用。
5. 成员在「个人工作台」选择归属组，查看授权、组额度和个人用量。新个人 Key 默认有效期 90 天，完整值只在创建时返回。离组会停用该身份的所有 Key，重新入组生成新的主体，旧 Key、旧任务和幂等记录不会随之转移。

| 角色 | 生效范围与能力 |
| --- | --- |
| 平台管理员 | 全平台账号、租户、项目、资源和发布管理。仅直接授予账号 |
| 租户管理员 | 所属租户下各项目的用户组、成员、角色、预算、分析和审计 |
| 项目管理员 | 指定项目内的管理和分析 |
| 开发者 | 个人 Key 与推理 |
| 财务分析员 | 项目费用和用量分析 |
| 审计员 | 项目审计与分析 |

自定义角色限定在单个项目，授权人不能授出自己没有的权限。用户组的模型和 Provider 与租户、项目、主体、Key 授权取交集。个人 Key 仅获得其归属组的推理权限。每次请求和新的上游派发都重新校验，已经发出的上游调用无法撤回。原主体和服务 Key 保留既有身份。旧管理端点限平台管理员访问，新增范围接口见 [OpenAPI](../api/admin.openapi.yaml)。

一个账号最多可加入 500 个未移除的组，停用组仍占用名额。超出时，邀请接口返回 `409 membership_limit`。升级前超出上限的账号仍可使用已有授权。先移出不再使用的组，再新增成员关系。移除请求需携带用户 ID、组 ID 和组成员列表返回的 `principal_id`。重新加入会生成新的主体，旧操作返回 409。

首次管理员激活后，`gateway_state.platform_initialized` 持久记录初始化状态。停用与重置平台账号时，系统按固定次序锁定操作者和目标账号，再检查操作者仍能登录。升级前需确认至少一名平台管理员可用，已初始化却没有可登录管理员的环境需先通过受控恢复流程修复。

## 迁移、分区与预算

1. 安排维护窗口，停止新流量并排空旧进程，记录待对账调用、未结金额、租户额度和运行中任务数。先在恢复副本演练备份还原和迁移。为索引、分区与 WAL 预留空间。
2. 使用独立迁移身份执行 `make migrate-status`、`make migrate-up`。新版本需要独占部分表锁，创建全局 ID 索引并回填历史 ID。默认 SQL 超时 30 秒，大库按演练结果设置 `MIGRATION_STATEMENT_TIMEOUT`，例如 `30m`。迁移失败按[迁移手册](database-migrations.md)处理 dirty 状态。
3. 运行至迁移 `20261213000200_lifecycle`，为 `gateway_minute_accounts` 和 `gateway_outbox_quarantine` 等新增表授予 DML 权限。参考 [DML 授权](../deploy/dev-grants.sql) 替换 schema 和角色，另核对 `gateway_facts` 和 `gateway_delivery_facts` 视图的读取权。同步升级管理台与调用成员移除接口的客户端，确保传入当前 `principal_id`。仅新库执行一次 `bootstrap`。历史请求和调用保留在默认分区，原预留继续按旧格式清算。核对升级前后的笔数、费用、未知用量和 Key 可用性，再恢复流量。
4. 运行账号无 DDL 权限。由迁移身份每月执行 `SELECT public.gateway_extend_partitions(3)`，提前建立未来三个月的 UTC 分区。也可启用 Helm 的 `partitions.enabled`，单独提供 DDL Secret。漏建时数据进入默认分区，应先检查该分区后再补建。禁止直接删除含未决调用的分区。
5. 新账号、预留、分桶记录或待投递数据存在时回退 SQL 有保护。生产遇到问题优先前滚修复，必要时恢复匹配版本的数据库与二进制。恢复后重建投递队列，并人工核对上游已发出但本地状态不确定的调用，避免再次派发。

租户、项目、组及其模型级的月预算在 PostgreSQL 内分为 16 个额度桶。额度用尽时锁定同一范围的桶，按本月已用和跨月未结预留重新分配剩余额度。超估结算、核正和政策变更会使相关旧额度失效。无上限的分钟计数分散写入，启用上限后在单行串行准入并纳入先前分桶用量。主体和 Key 独立计量。

`gateway_minute_accounts` 按范围、身份、指标和桶复用计数行，窗口推进时原子重置。旧调用迟到结算时，只能更新同一窗口的分钟计数。账本、逐笔预留与月度费用独立保存。升级当分钟会同时纳入旧表已有用量。旧表中过期超过 24 小时、预留已清且不再被旧外键引用的分钟行按批回收。月度余额与未结凭证不走此清理路径。基数仍随主体、Key、模型和桶的组合增加，应持续监测实际行数与存储开销。

未知用量保留预留，禁止以清理 Redis 或删除账本的方式恢复预算。

## 数据分析与监控

默认使用 PostgreSQL 查询。启用 ClickHouse 时先在目标库应用 [建表 SQL](../deploy/clickhouse.sql)，所有进程使用相同的 `app.analytics: true`。admin 和 worker 还需 `CLICKHOUSE_URL`、`CLICKHOUSE_USER`、`CLICKHOUSE_PASSWORD`。生产使用 HTTPS。推理侧只写事务内的待投递记录。worker 批量投递，读取时通过版本与 `FINAL` 去重。仓库故障时保留队列，需监测延迟和 PostgreSQL 剩余空间。

首次启用、从旧请求版本升级或恢复数据后，按时间分段运行 [回填脚本](../deploy/analytics-backfill.sql)。用已配置好数据库身份的 psql 执行，`since`、`until` 是 UTC Unix 秒，左闭右开，单次最多一小时。大流量库可缩到每批 5 至 30 秒，等待积压回落。回放仅涉及仍保留的终态明细。

```sh
psql -X -v schema=public -v since="$FROM_UNIX" -v until="$TO_UNIX" -f deploy/analytics-backfill.sql
```

旧版请求使用固定版本 1。新迁移将历史事实的起始版本设为 2，后续终态变更递增版本。升级后对仍有明细的历史区间执行回填，等待投递完成并核对 `FINAL` 查询。无法关联到事实的事件移入 `gateway_outbox_quarantine`，单独计数告警。对旧版已经丢失的明细，需结合备份、审计与上游结算记录核对，再恢复事实或人工纠账。不要直接清空队列或重复扣费。

「数据分析」支持时间、模型、Provider、Deployment、用户组和用户维度。1、7、30 天的活跃人数按期间发起请求的个人账号去重，服务账号不计入。Provider 和 Deployment 只统计上游调用，费用只含已知价格与已知用量。运行中请求与待投递事件可能造成短暂差异。明细查询上限取 `retention.detail_days` 与 30 天中较小的值，登录会话中的 `analysis_days` 给出当前上限。分钟粒度限一天，明细分组最多 1,500 行。异步 JSON 导出只供申请人下载，下载时再次校验权限，结果保留一天。任务状态为 `pending`、`running`、`completed` 或 `failed`。每个 worker 原子领取任务，租约为 15 秒，单次查询预算 8 秒，最多尝试 3 次。首两次失败分别等待 1 秒和 4 秒，再进入待领取队列。过期任务可由其他 worker 接管，过期领取者无法覆盖新结果。报表、投递、归档、心跳和过期处理各有独立执行循环。

PostgreSQL 默认保留已结清明细 30 天、审计 90 天、已归档项目和模型日汇总 24 个月。归档月份只包含已归档数据。ClickHouse 明细 TTL 为 30 天。未对账记录及其必要证据在 PostgreSQL 持续保留。长期运行还需监控执行账户、索引、死元组和 WAL 的增长。

### 业务指标与告警

- `route_mind_inference_requests_total` 仅计推理 POST，按完成、拒绝、取消、网关失败、上游失败、交付失败分类，每请求计一次。业务失败率排除主动取消和拒绝，包含响应头已发出的流中断。HTTP 计数仍覆盖管理、健康探测等流量。
- `route_mind_gateway_processing_seconds` 统计服务端处理时长减去实际 Provider 调用区间的并集。Provider 区间含流式回调，指标不能单独区分其中的客户端背压。`route_mind_text_first_token_seconds` 统计流式对话进入执行阶段至首个非空文本事件的时长。两者都需配合端到端测试。
- `route_mind_outbox_lag_seconds` 表示最老的待投递事件年龄。`route_mind_outbox_quarantined` 大于零时应检查数据源，确认缺失记录及受影响区间。隔离项不会继续占用正常投递批次。
- 可在 `deploy/monitoring` 目录运行 `promtool check rules alerts.yml` 和 `promtool test rules alerts.test.yml` 验证流中断与两种时延超标场景。时延告警分别计算最近 5 分钟内不超过 50 ms、150 ms 的样本比例，持续 5 分钟低于 95%、99% 时独立触发。

### 本地监控组合

在开发环境加载 README 的变量，在仅可信本机网络可访问的环境运行以下示例。保留生成的独立凭据以便重启，避免写入 Git。Prometheus 从容器访问开发机的 19090 端口，使用单独 Bearer 令牌。可按本机网络调整监听地址与抓取目标。

```sh
export METRICS_ADDRESS=0.0.0.0:19090
export METRICS_TOKEN="$(openssl rand -hex 32)"
export CLICKHOUSE_URL=http://127.0.0.1:58123
export CLICKHOUSE_PASSWORD="$(openssl rand -hex 32)"
export GRAFANA_PASSWORD="$(openssl rand -hex 32)"
export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:54318
mkdir -p var/route-mind-logs
docker compose -f compose.yaml -f compose.monitoring.yaml up -d
bin/route-mind serve -conf "$RM_CONFIG" 2>>var/route-mind-logs/gateway.jsonl
```

`RM_CONFIG` 指向已启用管理台和分析的本地配置。访问 [Grafana](http://127.0.0.1:53000)、[Prometheus](http://127.0.0.1:59090) 和 [Alertmanager](http://127.0.0.1:59093)。Grafana 预置请求、SSE、耗时、限流、错误、连接池、积压和未知用量面板。Collector 将 OTLP 跟踪发到 Tempo，将指定目录中的网关 JSON 行日志发到 Loki。日志与跟踪通过 trace ID 关联。示例 Alertmanager 仅本地展示告警，生产需接入自己的值班接收器。

设置 `METRICS_ADDRESS` 后关闭业务端口的指标输出。独立端口需要至少 32 字节的 `METRICS_TOKEN`，数据库不可用时仍输出进程指标和 `route_mind_pg_available 0`。只允许受信采集端连接。生产分别抓取每个副本，复制 [告警规则](../deploy/monitoring/alerts.yml) 并根据服务目标调整窗口。禁止把个人 ID、Key、提示词和模型回复加入指标标签。

## 单区 Kubernetes

[Helm 模板](../deploy/helm/route-mind) 提供 inference、admin 和 worker 三组 Deployment、Service、PDB、HPA、健康检查与可选 Ingress。准备外部 PostgreSQL、Redis、ClickHouse、OTLP Collector 和存储，完成迁移、授权、建表与初始化。模板不会安装数据库或自动改写历史资源配置。

- 登录与激活仅累计校验失败。每个来源在 900 秒内允许 900 次失败，账号或初始管理员入口的失败额度为 10 次。默认使用直接连接地址。使用反向代理时，将实际受信代理的网段写入 `admin.trusted_proxy_cidrs`，Helm 对应 `trustedProxyCIDRs`。确保最外层代理覆盖或追加真实来源，服务端从右向左解析 `X-Forwarded-For`，在首个不受信的跳点停止。
- 在自有 values 中替换镜像、模型名、域名和证书，设置 `origin` 与公开 HTTPS 主机一致。Ingress 的 `/admin` 指向管理面，`/v1` 指向推理面。检查 SSE 不缓冲、无自动上游重试，负载均衡器和 Pod 排空时限覆盖最长请求。
- 预先创建 `existingSecret`，或在 `roles.<角色>.existingSecret` 分开指定。各角色需要 `DATABASE_URL`、`REDIS_URL`、注册的 Provider 凭据、`METRICS_TOKEN`。admin 额外需要 `ROUTE_MIND_ADMIN_KEY`。仓库凭据仅给启用分析的 admin 和 worker。数据库使用 `sslmode=verify-full`，Redis 使用带认证的 `rediss://`。各角色的环境与路由注册表需一致。
- `server.max_concurrent` 和 `gateway.max_concurrent` 为集群总限额，`local_concurrent` 限单副本。`coordination.request_shard_envs` 可配置有序 Redis 连接变量名，按主体稳定分配并拆分入口总容量。上游及共享 Provider 配额仍由主协调器管理。启用或更改分片、池绑定或总容量时按[资源变更流程](managed-gateway.md)排空并切换资源代次。
- 生产应配置 Redis 持久化与故障切换、无驱逐策略和监测。HPA 默认基于 CPU，可配置自定义指标适配器后启用 `customMetrics`。按最大副本数、滚动升级额外副本及迁移连接预算校准 PostgreSQL 连接池。默认最大副本合计 384 个业务连接，未含升级临时副本。
- 灾备演练目标为 RPO 5 分钟、RTO 30 分钟。使用物理备份与连续 WAL 归档恢复到隔离环境，核对账号、余额和分区，重新投递缺失事实，复核未决调用，在新协调代次上恢复单区域入口。记录实际恢复点及耗时后再决定是否满足目标。

```sh
helm lint deploy/helm/route-mind
helm template rm deploy/helm/route-mind -f "$VALUES" > /tmp/rm-rendered.yaml
go test -tags=helm ./internal/app -run TestHelmRoleConfigs
```

## 重复压测

使用独立、可销毁的 `TEST_DATABASE_URL`（库名以 `_test` 结尾）和 `TEST_REDIS_URL`。`make capacity` 在隔离 schema 和随机 Redis 命名空间中运行。可选仓库测试会写入独立 ClickHouse 表并保留至 TTL 到期，请使用专用测试库。测试绝不使用真实模型。默认小样本可快速检查计数与清算。

```sh
make capacity
export TEST_CLICKHOUSE_URL=http://127.0.0.1:58123
export TEST_CLICKHOUSE_PASSWORD="$CLICKHOUSE_PASSWORD"
CAPACITY_ANALYTICS=1 CAPACITY_USERS=1000000 CAPACITY_RPS=150 CAPACITY_SECONDS=30 \
  CAPACITY_STREAM_MS=12500 CAPACITY_REPLICAS=2 make capacity
```

流量按 80% SSE、10% 非流式对话、5% Embeddings、5% 六次调用的 Agent 生成。按计划时间发压，避免慢响应降低发压频率掩盖排队。工具在生成基础数据后更新账号和授权表的规划统计。分别输出发压排队、网关首部和客户端首部耗时，并按网关处理时间统计满足 50 ms、150 ms 的请求数。测试核对响应、上游调用数、结算、热点租户费用、剩余预留及监控样本量。启用分析时，每轮使用独立项目 ID，等待队列清空，并核对隔离数、ClickHouse 请求数、成功数、调用数和费用。正确性检查失败会返回非零。时延目标单独评估。

`CAPACITY_RPS` 支持 1 至 2,000，`CAPACITY_SECONDS` 支持 1 至 86,400。专用容量环境先分阶增加负载，再独立执行 24 小时稳态与双倍短时突发。按目标规模估算 24 小时约 8,640 万入口请求、1.08 亿次上游调用，提前规划磁盘、WAL、连接数和文件描述符。该工具在同一进程启动多个网关，集群验收还需使用独立发压端经过真实 Ingress，验证多节点扩缩容、断连、故障恢复和持续数据延迟。
