package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.t

/** How long ago, short: "now", "12 s", "4 min", "3 h", "2 d". */
fun ago(ms: Long, now: Long): String {
    if (ms <= 0) return ""
    val s = maxOf(0L, Math.round((now - ms) / 1000.0))
    return when {
        s < 5 -> t("now")
        s < 60 -> t("{n} s", "n" to s)
        s < 3600 -> t("{n} min", "n" to s / 60)
        s < 86_400 -> t("{n} h", "n" to s / 3600)
        else -> t("{n} d", "n" to s / 86_400)
    }
}
