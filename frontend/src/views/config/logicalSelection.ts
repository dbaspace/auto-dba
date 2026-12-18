export type Logical = {
  id?: string
  name: string
  engine: string
  members: string[]
  services: string[]
  revision?: number
}
export type Target = { id: string; engine: string; db: string; env: string; name: string }

export function draftSelection(targets: Target[], groups: Logical[], ids: string[]): Logical | string {
  if (!ids.length) return '请先勾选登记库'
  const dbs = targets.filter((t) => ids.includes(t.id))
  if (dbs.length !== ids.length || new Set(dbs.map((t) => t.engine)).size !== 1)
    return '请选择同一租户、同一类型的有效登记库'
  const owners = groups.filter((g) => g.members.some((id) => ids.includes(id)))
  if (owners.length > 1) return '勾选的登记库已分属不同逻辑库，请分别维护'

  const base = owners[0] || { name: dbs[0].db, engine: dbs[0].engine, members: [], services: [] }
  return { ...base, members: [...new Set([...base.members, ...ids])] }
}

export function serviceEdits(rows: Logical[], serviceID: string | undefined, linked: string[]) {
  return rows
    .filter((g) => serviceID && g.services.includes(serviceID) !== linked.includes(g.id!))
    .map((g) => ({ id: g.id, revision: g.revision, linked: linked.includes(g.id!) }))
}
