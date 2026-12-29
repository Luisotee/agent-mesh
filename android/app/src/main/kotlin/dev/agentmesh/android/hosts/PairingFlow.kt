package dev.agentmesh.android.hosts

import kotlinx.coroutines.delay
import com.connectrpc.Code
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.net.ApiException
import dev.agentmesh.android.net.DefaultRouteConnector
import dev.agentmesh.android.net.ConnectPairingApi
import dev.agentmesh.android.net.Fingerprint
import dev.agentmesh.android.net.PairingApi
import dev.agentmesh.android.net.PairingException
import dev.agentmesh.android.net.PairingPayload
import dev.agentmesh.android.net.Route
import dev.agentmesh.android.net.RouteException
import dev.agentmesh.android.net.describeFailure
import dev.agentmesh.android.net.redeemId
import dev.agentmesh.android.net.relayRefusal
import kotlinx.coroutines.CancellationException

/** How a pairing call reaches a route: the real one builds a pinned client without a token; a test stands in. */
fun interface PairingClients {
    fun open(route: Route): PairingApi

    companion object {
        val Default = PairingClients { ConnectPairingApi(DefaultRouteConnector().anonymous(it)) }
    }
}

/**
 * Pairing (docs/relay.md, "Pairing flow"): the code's one-time token is redeemed on its first route that answers
 * (direct first, then the relay), for a device token; the host is saved with the code's routes and pin, and the
 * daemon's id, so another daemon at the same address is noticed. A code works once, except that a try whose reply
 * was lost is answered again (the redeem id): a failure after the host accepted it that a retry can't mend (a full
 * disk) means the host must make a new one, and the message says so.
 */
class PairingFlow(private val repo: HostRepository, private val clients: PairingClients = PairingClients.Default) {
    /** The saved host this code is for: by the daemon's id, or (a host added by hand has none yet) by an address the code also names. */
    fun existingFor(payload: PairingPayload): Host? {
        val routes = payload.routes()
        return repo.hosts.value.firstOrNull { it.daemonId == payload.hostId }
            ?: repo.hosts.value.firstOrNull { h -> h.daemonId == null && h.routes.any { r -> routes.any { sameRoute(r, it, payload.hostId) } } }
    }

    /**
     * Why this code may not change a saved host, or null when it may. Anyone can make a link that names a paired host's
     * id (it is no secret) with a certificate of their own; a host keeps its certificate for life (meshd refuses to start
     * rather than make a new one), so a code for a saved host must name a certificate that host is already pinned to.
     * Otherwise pairing would replace the host's device token and add or re-pin routes to whoever made the link.
     */
    fun conflict(payload: PairingPayload, spent: Boolean = false): String? {
        val existing = existingFor(payload) ?: return null
        val pins = existing.routes.mapNotNull { r ->
            when (r) { is Route.Direct -> r.pinSha256; is Route.Relay -> r.pinSha256 }?.takeIf { it.isNotBlank() }?.let(Fingerprint::normalize)
        }.toSet()
        if (Fingerprint.normalize(payload.pinSha256) in pins) return null
        return if (pins.isEmpty()) {
            if (spent) t("This code names {name}, a host you added without a pinned certificate, so the app can't tell that the code came from it. Remove {name} in Hosts first if you want to pair it with this code. The code was used up: make a new one.", "name" to existing.name)
            else t("This code names {name}, a host you added without a pinned certificate, so the app can't tell that the code came from it. Remove {name} in Hosts first if you want to pair it with this code.", "name" to existing.name)
        } else {
            if (spent) t("This code names {name}, a host you already paired, but with a different certificate. A host keeps its certificate for life, so this code didn't come from it. If that host really was set up again, remove it in Hosts first, then pair. The code was used up: make a new one.", "name" to existing.name)
            else t("This code names {name}, a host you already paired, but with a different certificate. A host keeps its certificate for life, so this code didn't come from it. If that host really was set up again, remove it in Hosts first, then pair.", "name" to existing.name)
        }
    }

    suspend fun pair(payload: PairingPayload, deviceName: String): Host {
        // Before the redeem: a refused code is not spent, and nothing is saved.
        conflict(payload)?.let { throw PairingException(it) }
        val routes = payload.routes()
        val failures = mutableListOf<String>()
        var redeemed: dev.agentmesh.android.net.Redeemed? = null
        // The same id on every route and every try of this code: a host that took the token on a try whose reply was
        // lost answers the next one with a fresh token. Without a key the code is spent by the first try, as before.
        val rid = runCatching { redeemId(repo.redeemKey(), payload.token) }.getOrDefault("")
        var codeRefused = false
        for (route in routes) {
            suspend fun redeem() = clients.open(route).redeem(payload.token, deviceName.trim().ifEmpty { payload.deviceName }, rid)
            try {
                redeemed = try {
                    redeem()
                } catch (e: Exception) {
                    if (relayRefusal(e)?.code != "auth") throw e
                    // A relay that has only just been told of the code may refuse it once.
                    delay(RELAY_RETRY_MS)
                    redeem()
                }
                break
            } catch (e: CancellationException) {
                throw e
            } catch (e: ApiException) {
                // The host answered and said no (the relay's own refusals are not the host's): the same token fails on the other route too.
                if (relayRefusal(e)?.code == "auth") codeRefused = true
                if (relayRefusal(e) == null && e.code !in NOT_AN_ANSWER) {
                    throw PairingException(refusal(e, earlierFailures = failures))
                }
                failures += "${label(route)}: ${describeFailure(e)}"
            } catch (e: RouteException) {
                failures += "${label(route)}: ${e.message}"
            } catch (e: Exception) {
                if (relayRefusal(e)?.code == "auth") codeRefused = true
                failures += "${label(route)}: ${describeFailure(e)}"
            }
        }
        val got = redeemed ?: throw PairingException(if (codeRefused) spentCode() else t("Couldn't reach your computer. {failures}", "failures" to failures.joinToString(" ")))
        // The TLS pin already named the host; this is the host agreeing with the code about who it is.
        if (got.hostId != payload.hostId || Fingerprint.normalize(got.certFingerprint) != payload.pinSha256) {
            throw PairingException(t("The host that answered isn't the one in the code (the code was used up: make a new one)."))
        }
        val name = payload.hostName.ifEmpty { got.hostName }.ifEmpty { t("Host") }
        // The saved hosts may have changed during the call: the code must still agree with the one it would change.
        conflict(payload, spent = true)?.let { throw PairingException(it) }
        return try {
            // got.hostId and the pin equal the code's (checked above), so this is the host conflict() just accepted.
            val existing = existingFor(payload)
            if (existing != null) {
                // The same host paired again (a revoked device, a new relay): its entry gets the new routes and token.
                repo.update(existing.id, existing.name, mergeRoutes(existing.routes, routes), got.deviceToken)
                repo.setDaemonId(existing.id, got.hostId)
                repo.get(existing.id)!!
            } else {
                repo.add(name, routes, got.deviceToken, daemonId = got.hostId)
            }
        } catch (e: Exception) {
            throw PairingException(t("The host paired this device, but the app couldn't save it ({why}). Try the same code again while it is valid; else make a new one.", "why" to (e.message ?: e.javaClass.simpleName)))
        }
    }

    private companion object {
        const val RELAY_RETRY_MS = 2_000L

        /** Codes that say the call never got an answer from the host (or not a real one): the next route is tried. */
        val NOT_AN_ANSWER = setOf(Code.UNKNOWN, Code.UNAVAILABLE, Code.DEADLINE_EXCEEDED, Code.CANCELED)
    }

    /**
     * The host's routes after pairing again: each route the code names replaces the one of the same kind and address (it may carry a new
     * client token), and every other route the host had (a Tailscale address added by hand) is kept. Routes only the code names come last.
     */
    private fun mergeRoutes(existing: List<Route>, fromCode: List<Route>): List<Route> {
        val result = existing.toMutableList()
        for (r in fromCode) {
            val at = result.indexOfFirst { sameRoute(it, r) }
            if (at >= 0) result[at] = r else result.add(r)
        }
        return result
    }

    private fun sameRoute(a: Route, b: Route): Boolean = when {
        a is Route.Direct && b is Route.Direct -> a.url.trim().trimEnd('/').equals(b.url.trim().trimEnd('/'), ignoreCase = true)
        a is Route.Relay && b is Route.Relay -> a.relayTcp.equals(b.relayTcp, ignoreCase = true)
        else -> false
    }

    private fun sameRoute(a: Route, b: Route, hostId: String): Boolean = when {
        a is Route.Direct && b is Route.Direct -> a.url.trim().trimEnd('/').equals(b.url.trim().trimEnd('/'), ignoreCase = true)
        a is Route.Relay && b is Route.Relay -> a.relayTcp.equals(b.relayTcp, ignoreCase = true) && a.hostId == hostId
        else -> false
    }

    private fun label(r: Route) = when (r) { is Route.Direct -> t("direct ({address})", "address" to r.url); is Route.Relay -> t("relay ({address})", "address" to r.relayTcp) }

    private fun spentCode() = t("This code no longer works: it expired or was used. Make a new one on your computer.")

    private fun refusal(e: ApiException, earlierFailures: List<String>): String {
        val m = e.message.orEmpty()
        return when {
            // The host took the token on a route whose reply never came back, and could not answer again (an older host, or too late).
            "already used" in m /* lang:ok: the host's message is English */ && earlierFailures.isNotEmpty() ->
                t("This pairing code is used up. An earlier try ({earlier}) may have reached your computer before its reply was lost. Make a new code on your computer.", "earlier" to earlierFailures.first())
            "expired" in m || "unknown" in m || "already used" in m /* lang:ok: the host's message is English */ -> spentCode()
            else -> t("Your computer refused the pairing: {reason}", "reason" to m)
        }
    }
}
