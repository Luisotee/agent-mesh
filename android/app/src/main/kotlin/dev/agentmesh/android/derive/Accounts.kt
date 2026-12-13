package dev.agentmesh.android.derive

import dev.agentmesh.gen.agentmesh.v1.Account
import dev.agentmesh.gen.agentmesh.v1.AccountAuth
import dev.agentmesh.gen.agentmesh.v1.AccountPlan

/**
 * Accounts (`ListAccounts`), read the way the screens need them: each CLI's rows in pick order with the implicit
 * `default` first, the name to show, whether it is signed in, and what an agent bound to it says. An account's id is a
 * slug within its CLI; `default` is spelled "" in the API and shown as the user's own login.
 */

/** The CLI's accounts in pick order (`ListAccounts` is already sorted; a filter keeps that order). */
fun accountsOf(accounts: List<Account>, cli: String): List<Account> = accounts.filter { it.cli == cli }

/** The accounts an agent of [cli] may be moved to: every added one, without the implicit default. */
fun addedAccounts(accounts: List<Account>, cli: String): List<Account> = accountsOf(accounts, cli).filter { it.id.isNotEmpty() }

/** The name to draw for an account an agent is bound to: "" for the implicit default (silent on the model line). */
fun accountName(accounts: List<Account>, cli: String, id: String): String {
    if (id.isEmpty()) return ""
    return accountsOf(accounts, cli).firstOrNull { it.id == id }?.name ?: id
}

/** What an added account's binding is called in the app: a home login or a key kept on this host. */
fun methodLabel(method: String): String = when (method) {
    "key" -> "API key"
    "home" -> "Login"
    else -> method
}

/** "signed in", "not signed in", or empty for a host that doesn't read it. */
fun authLabel(a: Account): String = when (a.auth) {
    AccountAuth.ACCOUNT_AUTH_IN -> "signed in"
    AccountAuth.ACCOUNT_AUTH_OUT -> "not signed in"
    else -> ""
}

/** The plan an account is marked with, as `UpdateAccount` takes it. */
fun planOf(a: Account): AccountPlan = if (a.paid) AccountPlan.ACCOUNT_PLAN_PAID else AccountPlan.ACCOUNT_PLAN_FREE

/** The name the add dialog starts with: "Account 2" after the ones the CLI has, so two adds don't collide. */
fun nextAccountName(accounts: List<Account>, cli: String): String = "Account ${addedAccounts(accounts, cli).size + 2}"
