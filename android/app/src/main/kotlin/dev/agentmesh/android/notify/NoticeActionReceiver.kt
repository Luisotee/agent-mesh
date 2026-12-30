package dev.agentmesh.android.notify

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import dev.agentmesh.android.MeshApp
import dev.agentmesh.android.AlreadyAnswered
import dev.agentmesh.android.lang.t
import dev.agentmesh.gen.agentmesh.v1.MemoryChoice
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeout

/**
 * A notification's Approve and Reply. The app may have been started just for this, so it waits (briefly) for the
 * host's connection; the answer is an ordinary action of the registry, with the usual idempotency metadata.
 */
class NoticeActionReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val host = intent.getStringExtra(EXTRA_HOST) ?: return
        val agent = intent.getStringExtra(EXTRA_AGENT) ?: return
        val reply = if (intent.action == ACTION_REPLY) replyText(intent)?.takeIf { it.isNotBlank() } ?: return else null
        val container = (context.applicationContext as MeshApp).container
        val pending = goAsync()
        val choice = when (intent.action) {
            ACTION_MEMORY_MOVE -> MemoryChoice.MEMORY_CHOICE_MOVE
            ACTION_MEMORY_WAIT -> MemoryChoice.MEMORY_CHOICE_WAIT
            ACTION_MEMORY_KEEP -> MemoryChoice.MEMORY_CHOICE_KEEP
            else -> null
        }
        if (choice != null) {
            container.scope.launch {
                try {
                    withTimeout(timeoutMs) {
                        val rt = container.runtimes.first { it.containsKey(host) }[host]!!
                        container.connect(host)
                        rt.chooseMemory(choice)
                        container.notifier.cancel(host, agent)
                    }
                } catch (e: Exception) {
                    container.notifier.showError(host, agent, t("Couldn't reach the host"), t("Open the app to answer there."))
                } finally {
                    pending.finish()
                }
            }
            return
        }
        container.scope.launch {
            try {
                withTimeout(timeoutMs) {
                    val rt = container.runtimes.first { it.containsKey(host) }[host]!!
                    // The process may have been woken for this tap alone: connect this host, not every one.
                    container.connect(host)
                    val name = rt.state.value.agents[agent]?.name ?: t("the agent")
                    try {
                        // Not just connected: the snapshot and the run's messages too, or a guard would see an empty conversation.
                        rt.awaitFresh(agent)
                        if (reply == null) rt.approve(agent) else rt.answer(agent, reply)
                        container.notifier.cancel(host, agent)
                    } catch (e: AlreadyAnswered) {
                        container.notifier.cancel(host, agent)
                    } catch (e: TimeoutCancellationException) {
                        throw e
                    } catch (e: Exception) {
                        container.notifier.showError(host, agent, if (reply == null) t("Couldn't approve {name}'s plan", "name" to name) else t("Couldn't answer {name}", "name" to name), e.message ?: t("Open the app to try again."))
                    }
                }
            } catch (e: TimeoutCancellationException) {
                // A host that is up but whose messages didn't load is a different problem from one that can't be reached.
                val why = container.runtimes.value[host]?.waitingReason(agent)
                if (why != null) container.notifier.showError(host, agent, if (reply == null) t("Couldn't approve the plan") else t("Couldn't answer"), why)
                else container.notifier.showError(host, agent, t("Couldn't reach the host"), if (reply == null) t("Open the app to approve the plan there.") else t("Open the app to answer there."))
            } finally {
                pending.finish()
            }
        }
    }

    companion object {
        /** Everything, the host's runtime included, within the time a broadcast may take (about 10 s). A test shortens it. */
        @JvmStatic @androidx.annotation.VisibleForTesting var timeoutMs = 8_000L
    }
}
