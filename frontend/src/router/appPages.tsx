import React, { useMemo } from 'react'
import { Navigate, Route, Routes, useParams } from 'react-router-dom'
import Dashboard from '../views/dashboard/Dashboard'
import {
  AccessDomains,
  Accounts,
  ActiveAlerts,
  AgentManage,
  AIOpsIncidents,
  AIOpsKnowledge,
  AiAssistant,
  AlertActivity,
  AlertHistory,
  AlertInhibitions,
  AlertOncall,
  AlertRoutes,
  AlertRules,
  AlertSilences,
  ArchiveDashboard,
  ArchiveMonitor,
  ArchiveSettings,
  AuthConfig,
  BackupPolicies,
  BackupRestore,
  BackupRuns,
  BackupSettings,
  CdcCreate,
  CdcDetail,
  CdcList,
  ClientAccess,
  CloudAccounts,
  CloudPolicies,
  CloudPostgres,
  ClientAccessApply,
  CloudResourceApply,
  ClusterDeployEngine,
  ClusterDeployHub,
  CmdbAssets,
  CmdbAudit,
  CmdbDiscover,
  CmdbImportExport,
  CmdbSync,
  CmdbTags,
  CmdbTopology,
  CommonQuery,
  Connectors,
  CreateDb,
  BizServices,
  Databases,
  DbMonitor,
  DclGrants,
  DdlOrder,
  DdlReleaseCheck,
  DmlOrder,
  DnsChanges,
  DnsInspect,
  DnsNodes,
  DnsRecords,
  DnsServices,
  DnsTools,
  DnsZones,
  DolphinOps,
  DqlExport,
  DsAdmin,
  Environments,
  ExportWhitelist,
  FeAdmin,
  Flashback,
  FlashbackCloud,
  GlobalArgs,
  HaMaintain,
  HostDiskReportPage,
  InstanceOverview,
  Instances,
  K8sApps,
  K8sClusters,
  K8sDBClusters,
  K8sNetwork,
  K8sNodes,
  K8sOperators,
  K8sOverview,
  K8sResources,
  K8sStorage,
  K8sWorkloads,
  KafkaOrder,
  KafkaQuery,
  LoginLogs,
  LoginSessions,
  Masking,
  Menus,
  MenuPagePlaceholder,
  Migration,
  MigrationCreate,
  MigrationDetail,
  MigrationSchemaCompare,
  MigrationSettings,
  MonitorTargets,
  Multilang,
  MyAccessTokens,
  MysqlSlow,
  NacosAdmin,
  NacosOps,
  OssUpload,
  QueryAudits,
  RedisOrder,
  RedisQuery,
  RedisRdb,
  Regions,
  Report,
  ResourceApply,
  ReviewRules,
  ApproverTemplates,
  Roles,
  RunHistory,
  ScheduledJobs,
  Sessions,
  SlotList,
  SqlInsight,
  SlowSqlReport,
  SlowSqlReportView,
  SqlInsightSettings,
  SrNodes,
  SystemNotice,
  TaskList,
  Tenants,
  Terminal,
  TicketDetail,
  TicketList,
  TodoFollowUp,
  Users,
} from './lazyPages'
import PageErrorBoundary from './PageErrorBoundary'

function RedirectWithId({ toPrefix }: { toPrefix: string }) {
  const { id } = useParams()
  return <Navigate to={`${toPrefix}/${id || ''}`} replace />
}

/** 单个 Tab 面板：用固定 location 匹配路由，隐藏时组件仍挂载保活 */
export function TabPagePanel({ pathname, search }: { pathname: string; search?: string }) {
  const loc = useMemo(
    () => ({
      pathname,
      search: search || '',
      hash: '',
      state: null as unknown,
      key: pathname + (search || ''),
    }),
    [pathname, search],
  )

  return (
    <PageErrorBoundary fullViewport={false}>
    <React.Suspense fallback={<div style={{ padding: 24, color: '#667085' }}>加载中…</div>}>
    <Routes location={loc}>
      <Route path="/ops/dashboard" element={<Dashboard />} />
      <Route path="/metadata/database/search/dashboard" element={<Navigate to="/ops/dashboard" replace />} />

      <Route path="/ops/query" element={<CommonQuery />} />
      <Route path="/ops/kafka-query" element={<KafkaQuery />} />
      <Route path="/ops/redis-query" element={<RedisQuery />} />
      <Route path="/query/kafka" element={<Navigate to="/ops/kafka-query" replace />} />
      <Route path="/query/redis" element={<Navigate to="/ops/redis-query" replace />} />
      <Route path="/metadata/database/search/common/:db?/:table?" element={<Navigate to="/ops/query" replace />} />

      <Route path="/ops/tickets" element={<TicketList />} />
      <Route path="/ops/tickets/:id" element={<TicketDetail />} />
      <Route path="/ops/ddl" element={<DdlOrder />} />
      <Route path="/ops/ddl-release" element={<DdlReleaseCheck />} />
      <Route path="/metadata/database/search/serviceOperations/ddl-order" element={<Navigate to="/ops/ddl" replace />} />
      <Route path="/database/search/serviceOperations/ddl-order" element={<Navigate to="/ops/ddl" replace />} />
      <Route path="/ops/dml" element={<DmlOrder />} />
      <Route path="/metadata/database/search/serviceOperations/dml-order" element={<Navigate to="/ops/dml" replace />} />
      <Route path="/database/search/serviceOperations/dml-order" element={<Navigate to="/ops/dml" replace />} />
      <Route path="/ops/dql" element={<DqlExport />} />
      <Route path="/metadata/database/work-order/dql" element={<Navigate to="/ops/dql" replace />} />
      <Route path="/database/work-order/dql" element={<Navigate to="/ops/dql" replace />} />
      <Route path="/ops/createdb" element={<CreateDb />} />
      <Route path="/metadata/database/search/serviceOperations/createdb" element={<Navigate to="/ops/createdb" replace />} />
      <Route path="/database/search/serviceOperations/createdb" element={<Navigate to="/ops/createdb" replace />} />
      <Route path="/ops/dcl" element={<DclGrants />} />
      <Route path="/ops/resource-apply" element={<ResourceApply />} />
      <Route path="/ops/cloud-apply" element={<CloudResourceApply />} />
      <Route path="/ops/client-access-apply" element={<ClientAccessApply />} />
      <Route path="/ops/kafka" element={<KafkaOrder />} />
      <Route path="/ops/redis" element={<RedisOrder />} />
      <Route path="/ops/slots" element={<SlotList />} />

      <Route path="/ops/cdc" element={<CdcList />} />
      <Route path="/ops/cdc/create" element={<CdcCreate />} />
      <Route path="/ops/cdc/:id" element={<CdcDetail />} />
      <Route path="/metadata/database/search/serviceOperations/cdcSyncTask" element={<Navigate to="/ops/cdc" replace />} />
      <Route path="/metadata/database/search/serviceOperations/cdcSyncTask/create" element={<Navigate to="/ops/cdc/create" replace />} />
      <Route path="/metadata/database/search/serviceOperations/cdcSyncTask/:id" element={<RedirectWithId toPrefix="/ops/cdc" />} />
      <Route path="/database/search/serviceOperations/cdcSyncTask" element={<Navigate to="/ops/cdc" replace />} />
      <Route path="/database/search/serviceOperations/cdcSyncTask/create" element={<Navigate to="/ops/cdc/create" replace />} />
      <Route path="/database/search/serviceOperations/cdcSyncTask/:id" element={<RedirectWithId toPrefix="/ops/cdc" />} />

      <Route path="/ops/migration" element={<Migration />} />
      <Route path="/ops/migration/create" element={<MigrationCreate />} />
      <Route path="/ops/migration/settings" element={<MigrationSettings />} />
      <Route path="/ops/migration/compare" element={<MigrationSchemaCompare />} />
      <Route path="/ops/migration/:id" element={<MigrationDetail />} />
      <Route path="/metadata/database/search/serviceOperations/migration" element={<Navigate to="/ops/migration" replace />} />
      <Route path="/metadata/database/search/serviceOperations/migration/create" element={<Navigate to="/ops/migration/create" replace />} />
      <Route path="/metadata/database/search/serviceOperations/migration/settings" element={<Navigate to="/ops/migration/settings" replace />} />
      <Route path="/metadata/database/search/serviceOperations/migration/:id" element={<RedirectWithId toPrefix="/ops/migration" />} />
      <Route path="/database/search/serviceOperations/migration" element={<Navigate to="/ops/migration" replace />} />
      <Route path="/database/search/serviceOperations/migration/create" element={<Navigate to="/ops/migration/create" replace />} />
      <Route path="/database/search/serviceOperations/migration/settings" element={<Navigate to="/ops/migration/settings" replace />} />
      <Route path="/database/search/serviceOperations/migration/:id" element={<RedirectWithId toPrefix="/ops/migration" />} />

      <Route path="/ops/flashback" element={<Navigate to="/ops/flashback/dashboard" replace />} />
      <Route path="/ops/flashback/dashboard" element={<Flashback />} />
      <Route path="/ops/flashback/tasks" element={<Flashback />} />
      <Route path="/ops/flashback/history" element={<Flashback />} />
      <Route path="/ops/flashback/history/:id" element={<Flashback />} />
      <Route path="/ops/flashback/cloud" element={<FlashbackCloud />} />
      <Route path="/metadata/database/search/serviceOperations/flashback" element={<Navigate to="/ops/flashback/dashboard" replace />} />
      <Route path="/database/search/serviceOperations/flashback" element={<Navigate to="/ops/flashback/dashboard" replace />} />

      <Route path="/ops/archive" element={<Navigate to="/ops/archive/dashboard" replace />} />
      <Route path="/ops/archive/dashboard" element={<ArchiveDashboard />} />
      <Route path="/ops/archive/tasks" element={<TaskList />} />
      <Route path="/ops/archive/runs" element={<RunHistory />} />
      <Route path="/ops/archive/monitor" element={<ArchiveMonitor />} />
      <Route path="/ops/archive/settings" element={<ArchiveSettings />} />
      <Route path="/ops/archive/masking" element={<Masking />} />
      <Route path="/ops/archive/report" element={<Report />} />
      <Route path="/metadata/database/search/archiverManager" element={<Navigate to="/ops/archive/dashboard" replace />} />
      <Route path="/metadata/database/search/archiverManager/archiveDashboard" element={<Navigate to="/ops/archive/dashboard" replace />} />
      <Route path="/metadata/database/search/serviceOperations/archiverManager/archiveDashboard" element={<Navigate to="/ops/archive/dashboard" replace />} />
      <Route path="/metadata/database/search/serviceOperations/archiverManager/archiverList" element={<Navigate to="/ops/archive/tasks" replace />} />
      <Route path="/metadata/database/search/serviceOperations/archiverManager/archivetaskMonitor" element={<Navigate to="/ops/archive/monitor" replace />} />
      <Route path="/metadata/database/search/serviceOperations/archiverManager/archivetaskSetting" element={<Navigate to="/ops/archive/settings" replace />} />

      <Route path="/ops/backup" element={<Navigate to="/ops/backup/policies" replace />} />
      <Route path="/ops/backup/policies" element={<BackupPolicies />} />
      <Route path="/ops/backup/runs" element={<BackupRuns />} />
      <Route path="/ops/backup/restore" element={<BackupRestore />} />
      <Route path="/ops/backup/settings" element={<BackupSettings />} />

      <Route path="/k8s/clusters" element={<K8sClusters />} />
      <Route path="/k8s/overview" element={<K8sOverview />} />
      <Route path="/k8s/nodes" element={<K8sNodes />} />
      <Route path="/k8s/workloads" element={<K8sWorkloads />} />
      <Route path="/k8s/network" element={<K8sNetwork />} />
      <Route path="/k8s/storage" element={<K8sStorage />} />
      <Route path="/k8s/resources" element={<K8sResources />} />
      <Route path="/k8s/operators" element={<K8sOperators />} />
      <Route path="/k8s/db-clusters" element={<K8sDBClusters />} />
      <Route path="/k8s/apps" element={<K8sApps />} />

      <Route path="/ops/sql-insight" element={<SqlInsight />} />
      <Route path="/ops/slow-sql-report" element={<SlowSqlReport />} />
      <Route path="/ops/slow-sql-report/:id" element={<SlowSqlReportView />} />
      <Route path="/ops/cloud/postgres" element={<CloudPostgres engine="postgres" />} />
      <Route path="/ops/cloud/mysql" element={<CloudPostgres engine="mysql" />} />
      <Route path="/ops/cloud/redis" element={<CloudPostgres engine="redis" />} />
      <Route path="/ops/cloud/kafka" element={<CloudPostgres engine="kafka" />} />
      <Route path="/ops/cloud/hosts" element={<CloudPostgres engine="host" />} />
      <Route path="/ops/cloud/postgres/apply" element={<Navigate to="/ops/cloud-apply?engine=postgres" replace />} />
      <Route path="/ops/cloud/mysql/apply" element={<Navigate to="/ops/cloud-apply?engine=mysql" replace />} />
      <Route path="/ops/cloud/redis/apply" element={<Navigate to="/ops/cloud-apply?engine=redis" replace />} />
      <Route path="/ops/cloud/kafka/apply" element={<Navigate to="/ops/cloud-apply?engine=kafka" replace />} />
      <Route path="/ops/cloud/hosts/apply" element={<Navigate to="/ops/cloud-apply?engine=host" replace />} />
      <Route path="/ops/cloud/policies" element={<CloudPolicies />} />
      <Route path="/ops/cloud/accounts" element={<Navigate to="/config/cloud-accounts" replace />} />
      <Route path="/config/cloud-accounts" element={<CloudAccounts />} />
      <Route path="/ops/instance-overview" element={<InstanceOverview />} />
      <Route path="/ops/instance-overview/reports/:id" element={<HostDiskReportPage />} />
      <Route path="/ops/redis-rdb" element={<RedisRdb />} />
      <Route path="/ops/db-monitor" element={<Navigate to="/ops/db-monitor/postgres" replace />} />
      <Route path="/ops/db-monitor/postgres" element={<DbMonitor engine="postgres" />} />
      <Route path="/ops/db-monitor/mysql" element={<DbMonitor engine="mysql" />} />
      <Route path="/ops/db-monitor/redis" element={<DbMonitor engine="redis" />} />
      <Route path="/ops/db-monitor/starrocks" element={<DbMonitor engine="starrocks" />} />
      <Route path="/ops/db-monitor/clickhouse" element={<DbMonitor engine="clickhouse" />} />
      <Route path="/ops/db-monitor/kafka" element={<DbMonitor engine="kafka" />} />
      <Route path="/ops/db-monitor/tidb" element={<DbMonitor engine="tidb" />} />
      <Route path="/ops/db-monitor/cockroachdb" element={<DbMonitor engine="cockroachdb" />} />
      <Route path="/ops/db-monitor/cassandra" element={<DbMonitor engine="cassandra" />} />
      <Route path="/ops/db-monitor/oceanbase" element={<DbMonitor engine="oceanbase" />} />
      <Route path="/ops/db-monitor/host" element={<DbMonitor engine="host" />} />
      <Route path="/ops/db-monitor/mongodb" element={<DbMonitor engine="mongodb" />} />
      <Route path="/ops/db-monitor/oracle" element={<DbMonitor engine="oracle" />} />
      <Route path="/ops/db-monitor/elasticsearch" element={<DbMonitor engine="elasticsearch" />} />
      <Route path="/ops/db-monitor/sqlserver" element={<DbMonitor engine="sqlserver" />} />
      <Route path="/ops/db-monitor/debezium" element={<DbMonitor engine="debezium" />} />
      <Route path="/ops/db-monitor/dolphinscheduler" element={<DbMonitor engine="dolphinscheduler" />} />
      <Route path="/metadata/database/search/serviceOperations/activitysnapshot" element={<Navigate to="/ops/sql-insight" replace />} />
      <Route path="/database/search/serviceOperations/activitysnapshot" element={<Navigate to="/ops/sql-insight" replace />} />
      <Route path="/ops/sessions" element={<Sessions />} />
      <Route path="/ops/mysql-slow" element={<MysqlSlow />} />
      <Route path="/metadata/database/search/serviceOperations/process" element={<Navigate to="/ops/sessions" replace />} />
      <Route path="/database/search/serviceOperations/process" element={<Navigate to="/ops/sessions" replace />} />
      <Route path="/ops/multilang" element={<Multilang />} />
      <Route path="/ops/dolphin" element={<DolphinOps />} />
      <Route path="/ops/nacos" element={<NacosOps />} />
      <Route path="/ops/sr" element={<SrNodes />} />
      <Route path="/ops/cluster-deploy" element={<ClusterDeployHub />} />
      <Route path="/ops/cluster-deploy/:engine" element={<ClusterDeployEngine />} />
      <Route path="/ops/sr-cluster" element={<Navigate to="/ops/cluster-deploy/starrocks" replace />} />
      <Route path="/ops/terminal" element={<Terminal />} />
      <Route path="/ops/ha" element={<HaMaintain />} />

      <Route path="/cmdb/assets" element={<CmdbAssets />} />
      <Route path="/cmdb/topology" element={<CmdbTopology />} />
      <Route path="/cmdb/tags" element={<CmdbTags />} />
      <Route path="/cmdb/discover" element={<CmdbDiscover />} />
      <Route path="/cmdb/import-export" element={<CmdbImportExport />} />
      <Route path="/cmdb/audit" element={<CmdbAudit />} />
      <Route path="/cmdb/sync" element={<CmdbSync />} />

      <Route path="/config/instances" element={<Instances />} />
      <Route path="/config/regions" element={<Regions />} />
      <Route path="/config/environments" element={<Environments />} />
      <Route path="/config/sql-executors" element={<Navigate to="/config/agents?tab=sql" replace />} />
      <Route path="/dns" element={<Navigate to="/dns/records" replace />} />
      <Route path="/dns/services" element={<DnsServices />} />
      <Route path="/dns/records" element={<DnsRecords />} />
      <Route path="/dns/zones" element={<DnsZones />} />
      <Route path="/dns/nodes" element={<DnsNodes />} />
      <Route path="/dns/changes" element={<DnsChanges />} />
      <Route path="/dns/tools" element={<DnsTools />} />
      <Route path="/dns/inspect" element={<DnsInspect />} />
      <Route path="/config/dns" element={<Navigate to="/dns/records" replace />} />
      <Route path="/config/tags" element={<Navigate to="/cmdb/tags" replace />} />
      <Route path="/config/connectors" element={<Connectors />} />
      <Route path="/config/agents" element={<AgentManage />} />
      <Route path="/config/oss" element={<OssUpload />} />
      <Route path="/config/monitor-targets" element={<MonitorTargets />} />
      <Route path="/config/fe-admin" element={<FeAdmin />} />
      <Route path="/config/ds-admin" element={<DsAdmin />} />
      <Route path="/config/nacos-admin" element={<NacosAdmin />} />
      <Route path="/config/scheduled-jobs" element={<ScheduledJobs />} />
      <Route path="/metadata/database/manage/connector" element={<Navigate to="/config/connectors" replace />} />
      <Route path="/config/databases" element={<Databases />} />
      <Route path="/config/services" element={<BizServices />} />
      <Route path="/config/domains" element={<AccessDomains />} />
      <Route path="/config/accounts" element={<Accounts />} />
      <Route path="/metadata/database/manage/account" element={<Navigate to="/config/accounts" replace />} />
      <Route path="/database/manage/account" element={<Navigate to="/config/accounts" replace />} />
      <Route path="/config/review-rules" element={<ReviewRules />} />
      <Route path="/config/approver-templates" element={<ApproverTemplates />} />
      <Route path="/config/sql-insight" element={<SqlInsightSettings />} />
      <Route path="/metadata/database/manage/goinception" element={<Navigate to="/config/review-rules" replace />} />
      <Route path="/database/manage/goinception" element={<Navigate to="/config/review-rules" replace />} />
      <Route path="/config/args" element={<GlobalArgs />} />
      <Route path="/config/system-notice" element={<SystemNotice />} />
      <Route path="/config/menus" element={<Menus />} />
      <Route path="/config/roles" element={<Roles />} />
      <Route path="/config/users" element={<Users />} />
      <Route path="/config/tenants" element={<Tenants />} />
      <Route path="/config/login-logs" element={<LoginLogs />} />
      <Route path="/config/login-sessions" element={<LoginSessions />} />
      <Route path="/config/query-audits" element={<QueryAudits />} />
      <Route path="/config/export-whitelist" element={<ExportWhitelist />} />
      <Route path="/config/client-access" element={<ClientAccess />} />
      <Route path="/config/my-access-tokens" element={<MyAccessTokens />} />
      <Route path="/config/ldap" element={<AuthConfig />} />

      <Route path="/ops/todo" element={<TodoFollowUp />} />
      <Route path="/ops/alerts" element={<ActiveAlerts />} />
      <Route path="/ops/alerts/activity" element={<AlertActivity />} />
      <Route path="/ops/alerts/history" element={<AlertHistory />} />
      <Route path="/ops/alerts/rules" element={<AlertRules />} />
      <Route path="/ops/alerts/silences" element={<AlertSilences />} />
      <Route path="/ops/alerts/routes" element={<AlertRoutes />} />
      <Route path="/ops/alerts/inhibitions" element={<AlertInhibitions />} />
      <Route path="/ops/alerts/oncall" element={<AlertOncall />} />
      <Route path="/ops/aiops/knowledge" element={<AIOpsKnowledge />} />
      <Route path="/ops/ai-assistant" element={<AiAssistant />} />
      <Route path="/ops/aiops/incidents" element={<AIOpsIncidents />} />

      <Route path="*" element={<MenuPagePlaceholder pathname={pathname} />} />
    </Routes>
    </React.Suspense>
    </PageErrorBoundary>
  )
}
