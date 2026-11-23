import React, { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { Tag, Tooltip } from 'antd'
import { Perm, usePermission } from '../../hooks/usePermission'
import { DnsService, loadServices } from './dnsApi'

/** 记录全平台一份，列出当前由哪些已关联服务应答。没有服务页权限时不显示。 */
export default function DnsServingHint() {
  const { hasUrn } = usePermission()
  const allowed = hasUrn(Perm.dns.services)
  const [services, setServices] = useState<DnsService[] | null>(null)

  useEffect(() => {
    if (!allowed) return
    loadServices().then((r) => setServices(r.services)).catch(() => setServices(null))
  }, [allowed])

  if (!allowed || services === null) return null
  return (
    <div style={{ color: '#8c8c8c', fontSize: 12, marginBottom: 8 }}>
      {services.length === 0 ? (
        <>还没有关联的 DNS 服务，记录保存后不会被任何节点应答。到 <Link to="/dns/services">服务</Link> 接管已有 DNS，或在集群部署中安装。</>
      ) : (
        <>
          当前由这些服务应答：
          {services.map((s) => (
            <Tooltip key={s.id} title={`${s.online_count}/${s.node_count} 个节点在线${s.db_connected ? '' : '，未连上解析库'}`}>
              <Tag color={s.online_count > 0 ? 'green' : s.db_connected ? 'red' : 'default'} style={{ marginInlineEnd: 4 }}>{s.name}</Tag>
            </Tooltip>
          ))}
          <Link to="/dns/services">管理服务</Link>
        </>
      )}
    </div>
  )
}
