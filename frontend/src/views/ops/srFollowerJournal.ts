type Live = { role?: string; alive?: string; replayed_journal_id?: string }
type Sample = { leader: string; leaderId: bigint; replayed: bigint; count: number }
export type JournalHistory = Record<string, Sample>

function position(row: Live) {
  const id = row.replayed_journal_id
  return /^(true|1|yes|y|t)$/i.test(row.alive || '') && id && /^\d+$/.test(id) ? BigInt(id) : undefined
}

// Use existing live refreshes only. A moving follower with a small gap is normal.
export function sampleFollowerJournals(previous: JournalHistory, live: Record<string, Live>): JournalHistory {
  const leaders = Object.entries(live).filter(([, row]) => row.role === 'LEADER')
  if (leaders.length !== 1) return {}
  const [leader, row] = leaders[0]
  const leaderId = position(row)
  if (leaderId === undefined) return {}
  const next: JournalHistory = {}
  for (const [id, follower] of Object.entries(live)) {
    if (follower.role !== 'FOLLOWER') continue
    const replayed = position(follower)
    if (replayed === undefined || replayed >= leaderId) continue
    const last = previous[id]
    const count = last?.leader === leader && last.replayed === replayed && leaderId >= last.leaderId
      ? last.count + Number(leaderId > last.leaderId) : 1
    next[id] = { leader, leaderId, replayed, count }
  }
  return next
}
