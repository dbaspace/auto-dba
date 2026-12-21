export type GrantLabels = Record<string, Map<string, string> | null>

export function grantResourceName(labels: GrantLabels, type: string, id: string) {
  const byID = labels[type]
  if (!(byID instanceof Map)) return byID === null ? '名称加载失败 · ' + id : id
  return byID.get(id) || (type === 'biz_service' ? '服务已失效 · ' + id : id)
}
