import type { Account } from '../shared/types.js'
import { codexPlan } from './account-inspection.js'

const SHANGHAI_OFFSET = 8 * 3_600_000
const nameDate = /^(?:([0-9]{4})年([0-9]{1,2})月([0-9]{1,2})日|([0-9]{4})-([0-9]{1,2})-([0-9]{1,2}))$/

export interface PlusSchedulingExpiry { at: number; source: 'subscription' | 'name_estimate' }

export function plusSchedulingExpiry(account: Account, now = Date.now()): PlusSchedulingExpiry | null {
  const raw = account.credentials?.subscription_expires_at
  if (typeof raw === 'string' && raw.trim()) {
    const text = raw.trim()
    const parts = text.match(/^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/)
    const date = parts ? new Date(Date.UTC(Number(parts[1]), Number(parts[2]) - 1, Number(parts[3]))) : null
    const valid = date && date.getUTCFullYear() === Number(parts![1]) && date.getUTCMonth() + 1 === Number(parts![2]) && date.getUTCDate() === Number(parts![3]) && Number(parts![4]) < 24 && Number(parts![5]) < 60 && Number(parts![6]) < 60
    const expires = valid ? Date.parse(text) : NaN
    if (Number.isFinite(expires)) return { at: expires, source: 'subscription' }
  }
  if (codexPlan(account) !== 'plus') return null
  const dates = account.name.trim().split(/\s+/).map(token => token.match(nameDate)).filter(match => match !== null)
  if (dates.length !== 1) return null
  const match = dates[0]!
  const [year, month, day] = (match[1] ? match.slice(1, 4) : match.slice(4, 7)).map(Number)
  if (year! < 2000) return null
  const start = new Date(Date.UTC(year!, month! - 1, day!))
  if (start.getUTCFullYear() !== year || start.getUTCMonth() + 1 !== month || start.getUTCDate() !== day || start.getTime() - SHANGHAI_OFFSET > now) return null
  // Calendar months clamp to the next month's last day, including leap years.
  const lastDay = new Date(Date.UTC(year!, month! + 1, 0)).getUTCDate()
  const expires = Date.UTC(year!, month!, Math.min(day!, lastDay)) - SHANGHAI_OFFSET
  // Elapsed estimates remain urgent while the caller still considers the account eligible Plus.
  return { at: expires, source: 'name_estimate' }
}
