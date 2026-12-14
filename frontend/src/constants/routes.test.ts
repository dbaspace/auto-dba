import { describe, expect, it } from 'vitest'
import { pathAllowed } from './routes'

describe('pathAllowed ddl release', () => {
  it('opens the release page for people who can see tickets', () => {
    expect(pathAllowed('/ops/ddl-release', ['/ops/tickets'])).toBe(true)
  })

  it('keeps the release page closed without the ticket list', () => {
    expect(pathAllowed('/ops/ddl-release', ['/ops/dashboard'])).toBe(false)
  })
})
