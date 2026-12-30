package dev.agentmesh.android.notify

import android.Manifest
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import dev.agentmesh.android.MainActivity
import dev.agentmesh.android.R
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

/** Where a notification's tap (or a link) goes: an agent's screen on a host, on one of its tabs. */
data class DeepLink(val hostId: String, val agentId: String, val tab: Tab)

const val EXTRA_HOST = "host"
const val EXTRA_AGENT = "agent"
const val EXTRA_TAB = "tab"
const val ACTION_APPROVE = "dev.agentmesh.android.APPROVE"
const val ACTION_REPLY = "dev.agentmesh.android.REPLY"
const val ACTION_MEMORY_MOVE = "dev.agentmesh.android.MEMORY_MOVE"
const val ACTION_MEMORY_WAIT = "dev.agentmesh.android.MEMORY_WAIT"
const val ACTION_MEMORY_KEEP = "dev.agentmesh.android.MEMORY_KEEP"
const val KEY_REPLY = "reply"

/**
 * Posts what [noticeFor] found. One notification per agent (a later one replaces the earlier), channels per
 * urgency, a tap that opens the agent, an Approve action on a plan and an inline Reply on a question, so the
 * common answers need no trip into the app.
 */
class Notifier(private val context: Context) {
    private val manager = NotificationManagerCompat.from(context)

    init {
        createChannels()
    }

    /** Also after a change of language: a channel made again takes its new name, and keeps what the user set on it. */
    fun createChannels() {
        val sys = context.getSystemService(NotificationManager::class.java)
        sys.createNotificationChannel(NotificationChannel(CH_WAITING, t("Waiting on you"), NotificationManager.IMPORTANCE_HIGH).apply {
            description = t("Plans to approve, questions to answer, agents stopped at a prompt")
        })
        sys.createNotificationChannel(NotificationChannel(CH_REPORTS, t("Reports"), NotificationManager.IMPORTANCE_DEFAULT).apply {
            description = t("Agents that finished, failed or died")
        })
        sys.createNotificationChannel(NotificationChannel(CH_RECORDING, t("Recording"), NotificationManager.IMPORTANCE_LOW).apply {
            description = t("Shown while a recording captures the microphone")
        })
        sys.createNotificationChannel(NotificationChannel(CH_CONNECTION, t("Connection"), NotificationManager.IMPORTANCE_LOW).apply {
            description = t("Shown while the app keeps your hosts connected in the background")
        })
    }

    fun allowed(): Boolean =
        Build.VERSION.SDK_INT < 33 || context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED

    private fun id(hostId: String, agentId: String) = "$hostId:$agentId".hashCode()
    private fun tag(hostId: String) = "agent-mesh:$hostId"

    /** The (host, event) pairs posted lately, with their agent ([DOWN] once taken down): a push and the live stream may both bring the same event. */
    private val posted = object : LinkedHashMap<String, String>() {
        override fun removeEldestEntry(eldest: MutableMap.MutableEntry<String, String>?) = size > POSTED_MAX
    }

    /** Whether this event was already posted (and marks it posted). An event without a seq is never a repeat. */
    private fun repeat(hostId: String, n: Notice): Boolean {
        if (n.seq <= 0) return false
        val event = "$hostId:${n.seq}"
        synchronized(posted) {
            val was = posted[event]
            // The host sends a question once more, as held, when the user walks away from it: that one shows again.
            if (was != null && !(n.held && was == DOWN)) return true
            posted[event] = "$hostId:${n.agentId}"
            return false
        }
    }

    fun post(hostId: String, hostName: String?, n: Notice) {
        if (!allowed() || repeat(hostId, n)) return
        val nid = id(hostId, n.agentId)
        val waiting = n.kind in WAITING_KINDS
        val open = PendingIntent.getActivity(
            context, nid, Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP)
                .putExtra(EXTRA_HOST, hostId).putExtra(EXTRA_AGENT, n.agentId).putExtra(EXTRA_TAB, n.tab.name),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val title = tr(n.title)
        val body = tr(n.body)
        val b = NotificationCompat.Builder(context, if (waiting) CH_WAITING else CH_REPORTS)
            .setSmallIcon(R.drawable.ic_stat_mesh)
            .setContentTitle(title)
            .setContentText(body)
            .setStyle(NotificationCompat.BigTextStyle().bigText(body))
            .setContentIntent(open)
            .setAutoCancel(true)
            .setOnlyAlertOnce(false)
            .setSilent(n.held && !(waiting && heldAlerts()))
            .addExtras(android.os.Bundle().apply { putLong(EXTRA_SEQ, n.seq); putString(EXTRA_AGENT, n.agentId) })
            .setCategory(if (waiting) Notification.CATEGORY_MESSAGE else Notification.CATEGORY_STATUS)
        if (hostName != null) b.setSubText(hostName)
        when (n.kind) {
            NoticeKind.Plan -> b.addAction(0, t("Approve"), action(nid, ACTION_APPROVE, hostId, n.agentId, mutable = false))
            NoticeKind.Question -> {
                val reply = androidx.core.app.RemoteInput.Builder(KEY_REPLY).setLabel(t("Your answer")).build()
                b.addAction(NotificationCompat.Action.Builder(0, t("Reply"), action(nid, ACTION_REPLY, hostId, n.agentId, mutable = true)).addRemoteInput(reply).build())
            }
            // Both end by themselves on the host: a button tapped later would answer a question asked since.
            NoticeKind.Memory -> {
                b.setTimeoutAfter(5 * 60_000L)
                b.addAction(0, t("Move it now"), action(nid, ACTION_MEMORY_MOVE, hostId, n.agentId, mutable = false))
                b.addAction(0, t("Wait for it"), action(nid, ACTION_MEMORY_WAIT, hostId, n.agentId, mutable = false))
            }
            NoticeKind.Game -> b.setTimeoutAfter(60_000L).addAction(0, t("Keep it running"), action(nid, ACTION_MEMORY_KEEP, hostId, n.agentId, mutable = false))
            else -> {}
        }
        notifySafely(tag(hostId), nid, b.build())
    }

    private fun action(nid: Int, action: String, hostId: String, agentId: String, mutable: Boolean): PendingIntent =
        PendingIntent.getBroadcast(
            context, nid xor action.hashCode(),
            Intent(context, NoticeActionReceiver::class.java).setAction(action).putExtra(EXTRA_HOST, hostId).putExtra(EXTRA_AGENT, agentId),
            PendingIntent.FLAG_UPDATE_CURRENT or (if (mutable && Build.VERSION.SDK_INT >= 31) PendingIntent.FLAG_MUTABLE else PendingIntent.FLAG_IMMUTABLE),
        )

    /** The permission is checked in [allowed], but the user can revoke it at any moment: that is a lost notification, not a crash. */
    private fun notifySafely(tag: String, id: Int, n: Notification) {
        try {
            manager.notify(tag, id, n)
        } catch (_: SecurityException) {
        }
    }

    fun cancel(hostId: String, agentId: String) {
        synchronized(posted) { posted.entries.forEach { if (it.value == "$hostId:$agentId") it.setValue(DOWN) } }
        manager.cancel(tag(hostId), id(hostId, agentId))
    }

    /** When a held push last made a sound: one for all that arrive together. */
    private var heldAlert = 0L

    @Synchronized
    private fun heldAlerts(): Boolean {
        val now = android.os.SystemClock.elapsedRealtime()
        if (heldAlert != 0L && now - heldAlert < HELD_BATCH_MS) return false
        heldAlert = now
        return true
    }

    /** Takes down the host's notifications `gone` picks, by their notice's number, agent and whether they ask. */
    fun withdraw(hostId: String, gone: (seq: Long, agentId: String, asks: Boolean) -> Boolean) {
        val system = context.getSystemService(NotificationManager::class.java)
        for (up in system.activeNotifications) {
            if (up.tag != tag(hostId)) continue
            val extras = up.notification.extras
            val seq = extras.getLong(EXTRA_SEQ)
            if (gone(seq, extras.getString(EXTRA_AGENT).orEmpty(), up.notification.channelId == CH_WAITING)) {
                synchronized(posted) { posted.replace("$hostId:$seq", DOWN) }
                system.cancel(up.tag, up.id)
            }
        }
    }

    /** A notification about the host itself, with no agent and no action (a test push). */
    fun showInfo(hostId: String, title: String, text: String) {
        if (!allowed()) return
        notifySafely(
            tag(hostId), id(hostId, ""),
            NotificationCompat.Builder(context, CH_REPORTS).setSmallIcon(R.drawable.ic_stat_mesh).setContentTitle(title).setContentText(text)
                .setStyle(NotificationCompat.BigTextStyle().bigText(text)).setAutoCancel(true).build(),
        )
    }

    /**
     * A recording that did not go through whole (the microphone refused, parts the host never got, a host that did not finish
     * it): the full reason, which stays until the user has read it. The loud channel, as something only the user can fix.
     */
    fun showRecordingProblem(hostId: String, text: String) {
        if (!allowed()) return
        notifySafely(
            tag(hostId), id(hostId, "recording"),
            NotificationCompat.Builder(context, CH_WAITING).setSmallIcon(R.drawable.ic_stat_mesh).setContentTitle(t("The recording had a problem")).setContentText(text)
                .setStyle(NotificationCompat.BigTextStyle().bigText(text)).setAutoCancel(true)
                .setContentIntent(PendingIntent.getActivity(context, 0, Intent(context, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE)).build(),
        )
    }

    /** Replaces an agent's notification with the outcome of its action (an error the user should see). */
    fun showError(hostId: String, agentId: String, title: String, text: String) {
        if (!allowed()) return
        notifySafely(
            tag(hostId), id(hostId, agentId),
            NotificationCompat.Builder(context, CH_WAITING).setSmallIcon(R.drawable.ic_stat_mesh).setContentTitle(title).setContentText(text)
                .setStyle(NotificationCompat.BigTextStyle().bigText(text)).setAutoCancel(true).build(),
        )
    }

    companion object {
        /** The kinds that ask something of the user (the "stuck" class and the questions): the loud channel. */
        val WAITING_KINDS = setOf(NoticeKind.Plan, NoticeKind.Question, NoticeKind.Input, NoticeKind.Failed, NoticeKind.Error, NoticeKind.Memory, NoticeKind.Game)
        const val CH_WAITING = "waiting"
        const val CH_REPORTS = "reports"
        const val CH_CONNECTION = "connection"
        const val CH_RECORDING = "recording"
        private const val POSTED_MAX = 256
        private const val DOWN = ""
        private const val EXTRA_SEQ = "seq"
        private const val HELD_BATCH_MS = 60_000L
    }
}

/** The text typed into a notification's Reply, if any. */
fun replyText(intent: Intent): String? = androidx.core.app.RemoteInput.getResultsFromIntent(intent)?.getCharSequence(KEY_REPLY)?.toString()
