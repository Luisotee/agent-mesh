import { AccountAuth, AccountPlan, type Account } from './gen/agentmesh/v1/types_pb'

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

/** What an added account's binding is called in the app: a home login or a key kept on this host. */
export function methodLabel(method: string): string {
  if (method === 'key') return 'API key'
  if (method === 'home') return 'Login'
  return method
}

/** Whether the account is signed in, as the CLI's own state says. */
export function signedIn(a: Account): boolean {
  return a.auth === AccountAuth.IN
}

/** "signed in", "not signed in", or unknown for a host that doesn't read it. */
export function authLabel(a: Account): string {
  if (a.auth === AccountAuth.IN) return 'signed in'
  if (a.auth === AccountAuth.OUT) return 'not signed in'
  return ''
}

/** How the account is marked: paid or free. */
export function planLabel(paid: boolean): string {
  return paid ? 'paid' : 'free'
}

/** The plan an account is marked with, as `UpdateAccount` takes it. */
export function planOf(a: Account): AccountPlan {
  return a.paid ? AccountPlan.PAID : AccountPlan.FREE
}

/** The name the add dialog starts with: "Account 2" after the ones the CLI has, so two dialogs don't collide. */
export function nextAccountName(accounts: Account[], kind: string): string {
  return `Account ${addedAccounts(accounts, kind).length + 2}`
}
