CREATE TABLE IF NOT EXISTS route_mind_facts (
 entity LowCardinality(String), entity_id String, revision UInt64, ts UInt64,
 tenant_id String, project_id String, user_id String, group_id String,
 model LowCardinality(String), provider LowCardinality(String), deployment LowCardinality(String),
 requests UInt8, successes UInt8, attempts UInt8, tokens UInt64, cost UInt64,
 unknowns UInt8, unpriced UInt8, ttft UInt64
) ENGINE=ReplacingMergeTree(revision)
PARTITION BY toYYYYMM(toDateTime(ts,'UTC'))
ORDER BY (project_id,ts,entity,entity_id)
TTL toDateTime(ts,'UTC') + INTERVAL 30 DAY;
