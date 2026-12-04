package dev.agentmesh.android.record

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.update

/** What the app shows of a recording: kept here, not in a screen, so it is the same from every screen and while the service runs. */
data class RecState(
    val phase: Phase = Phase.Idle,
    val hostId: String = "",
    /** When it started, for the timer. */
    val startedAt: Long = 0,
    /** Segments closed and not yet on the host. */
    val pending: Int = 0,
    /** Segments that could not be sent after their retries: the transcript has a gap there. */
    val failed: Int = 0,
    /** The last thing that went wrong, for the user. */
    val error: String = "",
    /** While an audio file is being sent (`AudioImport`): how much of it, in percent; -1 when none is. */
    val importPercent: Int = -1,
) {
    enum class Phase { Idle, Recording, Finishing }
}

object RecordingHub {
    private val _state = MutableStateFlow(RecState())
    val state: StateFlow<RecState> get() = _state

    /** A voice message holds the microphone (the composer's mic): a recording waits for it, as it waits for a recording. */
    val voice = MutableStateFlow(false)

    val busy: Boolean get() = _state.value.phase != RecState.Phase.Idle

    internal fun update(f: (RecState) -> RecState) = _state.update(f)

    /** The recording ended; [error] stays for the screen to say. */
    internal fun end(error: String = "", failed: Int = 0) {
        _state.update { RecState(hostId = it.hostId, error = error, failed = failed) }
    }

    /** The user has read the last error or the gap warning. */
    fun clearError() = _state.update { if (it.phase == RecState.Phase.Idle) RecState() else it.copy(error = "") }
}
