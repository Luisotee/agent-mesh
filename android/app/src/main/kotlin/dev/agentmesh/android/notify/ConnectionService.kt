package dev.agentmesh.android.notify

import android.app.Notification
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.IBinder
import androidx.core.app.NotificationCompat
import androidx.core.app.ServiceCompat
import dev.agentmesh.android.MainActivity
import dev.agentmesh.android.MeshApp
import dev.agentmesh.android.R
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.store.ConnState
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.flatMapLatest
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch

/**
 * Holds the process (and so the hosts' event streams) alive while the app is in the background, which is what lets
 * a plan or a question notify the user. It only shows a quiet notification of its own; it does nothing else. It
 * stops itself when the setting is off or no host is saved.
 */
class ConnectionService : Service() {
    private val scope = CoroutineScope(Dispatchers.Main.immediate + Job())

    override fun onBind(intent: Intent?): IBinder? = null

    private var watching: Job? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val container = (application as MeshApp).container
        container.connectAll()
        ServiceCompat.startForeground(this, ID, build(this, t("Connecting…")), ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        // Started again on every foregrounding: one watcher only.
        watching?.cancel()
        watching = scope.launch {
            // The saved hosts decide whether to stay: the runtimes behind them are built a moment later.
            val connected = container.runtimes.flatMapLatest { rts ->
                if (rts.isEmpty()) kotlinx.coroutines.flow.flowOf(0)
                else combine(rts.values.map { it.state.map { s -> s.conn is ConnState.Ready } }) { ready -> ready.count { it } }
            }
            combine(connected, container.hosts.hosts, container.prefs.background) { up, hosts, on -> Triple(up, hosts.size, on) }.collect { (up, total, on) ->
                if (!on || total == 0) { stopSelf(); return@collect }
                val text = when {
                    up == total -> tn("Connected to {n} host", "Connected to {n} hosts", total)
                    up == 0 -> tn("Connecting to {n} host…", "Connecting to {n} hosts…", total)
                    else -> tn("{up} of {n} host connected", "{up} of {n} hosts connected", total, "up" to up)
                }
                getSystemService(android.app.NotificationManager::class.java).notify(ID, build(this@ConnectionService, text))
            }
        }
        return START_NOT_STICKY
    }

    override fun onDestroy() {
        scope.coroutineContext[Job]?.cancel()
        super.onDestroy()
    }

    companion object {
        private const val ID = 1

        private fun build(context: Context, text: String): Notification =
            NotificationCompat.Builder(context, Notifier.CH_CONNECTION)
                .setSmallIcon(R.drawable.ic_stat_mesh).setContentTitle("agent-mesh").setContentText(text).setOngoing(true).setSilent(true)
                .setContentIntent(PendingIntent.getActivity(context, 0, Intent(context, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE))
                .build()

        /** Start it (from the foreground: Android refuses a background start). */
        fun start(context: Context) = context.startForegroundService(Intent(context, ConnectionService::class.java))
    }
}
