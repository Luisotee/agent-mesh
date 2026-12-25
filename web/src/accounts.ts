import { AccountPlan, type Account } from './gen/agentmesh/v1/types_pb'
import { t } from '@/lang'

/**
 * Accounts (`ListAccounts`), read the way the screens need them: each CLI's rows in pick order with the implicit
 * `default` first, the name to show, whether it is signed in, and what an agent bound to it says. An account's id is a
 * slug within its CLI; `default` is spelled "" in the API and shown as the user's own login.
 */

/** The CLI's accounts in pick order (`ListAccounts` is already sorted; this keeps a filter's order). */
export function accountsOf(accounts: Account[], kind: string): Account[] {
  return accounts.filter((a) => a.cli === kind)
}

/** The accounts an agent of `kind` may be moved to: every added one, without the implicit default. */
export function addedAccounts(accounts: Account[], kind: string): Account[] {
  return accountsOf(accounts, kind).filter((a) => a.id !== '')
}

/** The name to draw for an account an agent is bound to: "" for the implicit default (silent on the model line). */
export function accountName(accounts: Account[], kind: string, id: string): string {
  if (!id) return ''
  return accountsOf(accounts, kind).find((a) => a.id === id)?.name ?? id
}

/** The plan an account is marked with, as `UpdateAccount` takes it. */
export function planOf(a: Account): AccountPlan {
  return a.paid ? AccountPlan.PAID : AccountPlan.FREE
}

/** The name the add dialog starts with: "Account 2" after the ones the CLI has, so two dialogs don't collide. */
export function nextAccountName(accounts: Account[], kind: string): string {
  return t('Account {n}', { n: addedAccounts(accounts, kind).length + 2 })
}
