package dev.agentmesh.android.net

import dev.agentmesh.gen.agentmesh.v1.RouteModelRequest
import dev.agentmesh.gen.agentmesh.v1.RouteModelResponse
import dev.agentmesh.gen.agentmesh.v1.GetLocalMemoryRequest
import dev.agentmesh.gen.agentmesh.v1.GetLocalMemoryResponse
import dev.agentmesh.gen.agentmesh.v1.SetLocalMemoryRequest
import dev.agentmesh.gen.agentmesh.v1.PermissionAnswer
import com.connectrpc.Code
import com.connectrpc.ConnectException
import com.connectrpc.ProtocolClientConfig
import com.connectrpc.ResponseMessage
import com.connectrpc.extensions.GoogleJavaLiteProtobufStrategy
import com.connectrpc.simpleTimeouts
import com.connectrpc.impl.ProtocolClient
import com.connectrpc.okhttp.ConnectOkHttpClient
import com.connectrpc.protocols.NetworkProtocol
import dev.agentmesh.android.lang.t
import dev.agentmesh.gen.agentmesh.v1.AddAttachmentRequest
import dev.agentmesh.gen.agentmesh.v1.GetAttachmentRequest
import dev.agentmesh.gen.agentmesh.v1.AddRecordingSegmentRequest
import dev.agentmesh.gen.agentmesh.v1.DiscardRecordingRequest
import dev.agentmesh.gen.agentmesh.v1.FinishRecordingRequest
import dev.agentmesh.gen.agentmesh.v1.ListRecordingsRequest
import dev.agentmesh.gen.agentmesh.v1.Recording
import dev.agentmesh.gen.agentmesh.v1.RecordingTrack
import dev.agentmesh.gen.agentmesh.v1.StartRecordingRequest
import dev.agentmesh.gen.agentmesh.v1.TranscribeAudioRequest
import dev.agentmesh.gen.agentmesh.v1.UpdateDaemonRequest
import dev.agentmesh.gen.agentmesh.v1.UpdateDaemonResponse
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentCommand
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.BacklogItem
import dev.agentmesh.gen.agentmesh.v1.DecidePermissionRequest
import dev.agentmesh.gen.agentmesh.v1.GetAgentProgressRequest
import dev.agentmesh.gen.agentmesh.v1.GetAgentProgressResponse
import dev.agentmesh.gen.agentmesh.v1.GetPromptSuggestionRequest
import dev.agentmesh.gen.agentmesh.v1.Host
import dev.agentmesh.gen.agentmesh.v1.ListHostsRequest
import dev.agentmesh.gen.agentmesh.v1.InstallPluginRequest
import dev.agentmesh.gen.agentmesh.v1.ListAgentCommandsRequest
import dev.agentmesh.gen.agentmesh.v1.ListAgentCommandsResponse
import dev.agentmesh.gen.agentmesh.v1.ListRewindsRequest
import dev.agentmesh.gen.agentmesh.v1.PreviewRewindRequest
import dev.agentmesh.gen.agentmesh.v1.PreviewRewindResponse
import dev.agentmesh.gen.agentmesh.v1.Rewind
import dev.agentmesh.gen.agentmesh.v1.RewindAgentRequest
import dev.agentmesh.gen.agentmesh.v1.RewindAgentResponse
import dev.agentmesh.gen.agentmesh.v1.RewindWhat
import dev.agentmesh.gen.agentmesh.v1.UndoRewindRequest
import dev.agentmesh.gen.agentmesh.v1.UndoRewindResponse
import dev.agentmesh.gen.agentmesh.v1.InterruptAgentRequest
import dev.agentmesh.gen.agentmesh.v1.ListBacklogRequest
import dev.agentmesh.gen.agentmesh.v1.ListRunsRequest
import dev.agentmesh.gen.agentmesh.v1.ListPermissionsRequest
import dev.agentmesh.gen.agentmesh.v1.DeleteKnowledgeHostRequest
import dev.agentmesh.gen.agentmesh.v1.DeleteKnowledgeNoteRequest
import dev.agentmesh.gen.agentmesh.v1.DeleteSecretRequest
import dev.agentmesh.gen.agentmesh.v1.GetGuidanceRequest
import dev.agentmesh.gen.agentmesh.v1.GuidanceLogRequest
import dev.agentmesh.gen.agentmesh.v1.GuidanceNote
import dev.agentmesh.gen.agentmesh.v1.GuidanceVersion
import dev.agentmesh.gen.agentmesh.v1.KnowledgeHost
import dev.agentmesh.gen.agentmesh.v1.KnowledgeNote
import dev.agentmesh.gen.agentmesh.v1.KnowledgeOwner
import dev.agentmesh.gen.agentmesh.v1.ListKnowledgeRequest
import dev.agentmesh.gen.agentmesh.v1.ListKnowledgeResponse
import dev.agentmesh.gen.agentmesh.v1.ListSecretsRequest
import dev.agentmesh.gen.agentmesh.v1.ConnectConnectorRequest
import dev.agentmesh.gen.agentmesh.v1.ConnectorRequest
import dev.agentmesh.gen.agentmesh.v1.DecideConnectorRequestRequest
import dev.agentmesh.gen.agentmesh.v1.DisallowConnectorRequest
import dev.agentmesh.gen.agentmesh.v1.DisconnectConnectorRequest
import dev.agentmesh.gen.agentmesh.v1.FinishConnectorRequest
import dev.agentmesh.gen.agentmesh.v1.FinishConnectorResponse
import dev.agentmesh.gen.agentmesh.v1.ListConnectorRequestsRequest
import dev.agentmesh.gen.agentmesh.v1.ListConnectorsRequest
import dev.agentmesh.gen.agentmesh.v1.ListConnectorsResponse
import dev.agentmesh.gen.agentmesh.v1.RenameConnectorAccountRequest
import dev.agentmesh.gen.agentmesh.v1.SetConnectorAccessRequest
import dev.agentmesh.gen.agentmesh.v1.SecretInfo
import dev.agentmesh.gen.agentmesh.v1.SecretUseRequest
import dev.agentmesh.gen.agentmesh.v1.DecideSecretUseRequest
import dev.agentmesh.gen.agentmesh.v1.RevokeSecretGrantRequest
import dev.agentmesh.gen.agentmesh.v1.SecretGrant
import dev.agentmesh.gen.agentmesh.v1.RevertGuidanceRequest
import dev.agentmesh.gen.agentmesh.v1.SetGuidanceRequest
import dev.agentmesh.gen.agentmesh.v1.SetKnowledgeHostOwnerRequest
import dev.agentmesh.gen.agentmesh.v1.SetKnowledgeHostRequest
import dev.agentmesh.gen.agentmesh.v1.SetKnowledgeNoteRequest
import dev.agentmesh.gen.agentmesh.v1.SetSecretPolicyRequest
import dev.agentmesh.gen.agentmesh.v1.SetSecretRequest
import dev.agentmesh.gen.agentmesh.v1.ListPluginsRequest
import dev.agentmesh.gen.agentmesh.v1.PendingPermission
import dev.agentmesh.gen.agentmesh.v1.Plugin
import dev.agentmesh.gen.agentmesh.v1.PromptAnswer
import dev.agentmesh.gen.agentmesh.v1.ListProjectsRequest
import dev.agentmesh.gen.agentmesh.v1.ListPromptsRequest
import dev.agentmesh.gen.agentmesh.v1.Project
import dev.agentmesh.gen.agentmesh.v1.CheckPlaceRequest
import dev.agentmesh.gen.agentmesh.v1.CheckPlaceResponse
import dev.agentmesh.gen.agentmesh.v1.EndProjectStartRequest
import dev.agentmesh.gen.agentmesh.v1.ListPlacesRequest
import dev.agentmesh.gen.agentmesh.v1.MarkReadRequest
import dev.agentmesh.gen.agentmesh.v1.ListPlacesResponse
import dev.agentmesh.gen.agentmesh.v1.ListProjectStartsRequest
import dev.agentmesh.gen.agentmesh.v1.PlaceSource
import dev.agentmesh.gen.agentmesh.v1.ProjectStart
import dev.agentmesh.gen.agentmesh.v1.StartProjectRequest
import dev.agentmesh.gen.agentmesh.v1.QueuedPrompt
import dev.agentmesh.gen.agentmesh.v1.RemoveBacklogItemRequest
import dev.agentmesh.gen.agentmesh.v1.Schedule
import dev.agentmesh.gen.agentmesh.v1.DeleteScheduleRequest
import dev.agentmesh.gen.agentmesh.v1.DisableScheduleRequest
import dev.agentmesh.gen.agentmesh.v1.EnableScheduleRequest
import dev.agentmesh.gen.agentmesh.v1.ListSchedulesRequest
import dev.agentmesh.gen.agentmesh.v1.RemovePluginRequest
import dev.agentmesh.gen.agentmesh.v1.RenameRunRequest
import dev.agentmesh.gen.agentmesh.v1.RequestBacklogStartRequest
import dev.agentmesh.gen.agentmesh.v1.HandOverRunRequest
import dev.agentmesh.gen.agentmesh.v1.ResumeAgentRequest
import dev.agentmesh.gen.agentmesh.v1.RetireAgentRequest
import dev.agentmesh.gen.agentmesh.v1.Run
import dev.agentmesh.gen.agentmesh.v1.StopAgentRequest
import dev.agentmesh.gen.agentmesh.v1.DeleteRunRequest
import dev.agentmesh.gen.agentmesh.v1.StopRunRequest
import dev.agentmesh.gen.agentmesh.v1.SendPromptAnywayRequest
import dev.agentmesh.gen.agentmesh.v1.WithdrawPromptRequest
import dev.agentmesh.gen.agentmesh.v1.SpawnAgentRequest
import dev.agentmesh.gen.agentmesh.v1.SpawnAgentResponse
import dev.agentmesh.gen.agentmesh.v1.LaunchArgs
import dev.agentmesh.gen.agentmesh.v1.StartRunRequest
import dev.agentmesh.gen.agentmesh.v1.StartSetupRequest
import dev.agentmesh.gen.agentmesh.v1.StartSetupResponse
import dev.agentmesh.gen.agentmesh.v1.AgentPullRequests
import dev.agentmesh.gen.agentmesh.v1.ListModelChoicesRequest
import dev.agentmesh.gen.agentmesh.v1.ListModelChoicesResponse
import dev.agentmesh.gen.agentmesh.v1.GetCostRequest
import dev.agentmesh.gen.agentmesh.v1.GetCostResponse
import dev.agentmesh.gen.agentmesh.v1.GetRunOverviewRequest
import dev.agentmesh.gen.agentmesh.v1.RunOverview
import dev.agentmesh.gen.agentmesh.v1.Account
import dev.agentmesh.gen.agentmesh.v1.AccountPlan
import dev.agentmesh.gen.agentmesh.v1.AddAccountRequest
import dev.agentmesh.gen.agentmesh.v1.AddAccountResponse
import dev.agentmesh.gen.agentmesh.v1.ClearModelHoldRequest
import dev.agentmesh.gen.agentmesh.v1.ClearModelHoldResponse
import dev.agentmesh.gen.agentmesh.v1.ListAccountsRequest
import dev.agentmesh.gen.agentmesh.v1.LoginAccountRequest
import dev.agentmesh.gen.agentmesh.v1.OpenSetupTerminalRequest
import dev.agentmesh.gen.agentmesh.v1.OpenSetupTerminalResponse
import dev.agentmesh.gen.agentmesh.v1.SetupStep
import dev.agentmesh.gen.agentmesh.v1.LoginAccountResponse
import dev.agentmesh.gen.agentmesh.v1.RemoveAccountRequest
import dev.agentmesh.gen.agentmesh.v1.RemoveAccountResponse
import dev.agentmesh.gen.agentmesh.v1.SetAccountKeyRequest
import dev.agentmesh.gen.agentmesh.v1.UpdateAccountRequest
import dev.agentmesh.gen.agentmesh.v1.GetUsageRequest
import dev.agentmesh.gen.agentmesh.v1.GetUsageResponse
import dev.agentmesh.gen.agentmesh.v1.HoldPullRequestRequest
import dev.agentmesh.gen.agentmesh.v1.ListAgentWaitsRequest
import dev.agentmesh.gen.agentmesh.v1.ListAgentWaitsResponse
import dev.agentmesh.gen.agentmesh.v1.ListAgentsRequest
import dev.agentmesh.gen.agentmesh.v1.ListPullRequestsRequest
import dev.agentmesh.gen.agentmesh.v1.ListWaitingRequest
import dev.agentmesh.gen.agentmesh.v1.PromptAgentRequest
import dev.agentmesh.gen.agentmesh.v1.PullRequest
import dev.agentmesh.gen.agentmesh.v1.ReadTranscriptRequest
import dev.agentmesh.gen.agentmesh.v1.ReadTranscriptResponse
import dev.agentmesh.gen.agentmesh.v1.SwitchAgentRequest
import dev.agentmesh.gen.agentmesh.v1.SwitchAgentResponse
import dev.agentmesh.gen.agentmesh.v1.Waiting
import dev.agentmesh.gen.agentmesh.v1.PushRegistration
import dev.agentmesh.gen.agentmesh.v1.RegisterPushRequest
import dev.agentmesh.gen.agentmesh.v1.TestPushRequest
import dev.agentmesh.gen.agentmesh.v1.UnregisterPushRequest
import dev.agentmesh.gen.agentmesh.v1.ApproveAgentRequest
import dev.agentmesh.gen.agentmesh.v1.ApproveAgentResponse
import dev.agentmesh.gen.agentmesh.term.v1.TermFrame
import dev.agentmesh.gen.agentmesh.v1.Cursor
import dev.agentmesh.gen.agentmesh.v1.CloseShellRequest
import dev.agentmesh.gen.agentmesh.v1.ListShellsRequest
import dev.agentmesh.gen.agentmesh.v1.OpenShellRequest
import dev.agentmesh.gen.agentmesh.v1.OpenTerminalRequest
import dev.agentmesh.gen.agentmesh.v1.Shell
import kotlinx.coroutines.channels.ReceiveChannel
import dev.agentmesh.gen.agentmesh.v1.ListMessagesRequest
import dev.agentmesh.gen.agentmesh.v1.ListMessagesResponse
import dev.agentmesh.gen.agentmesh.v1.Message
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.SendMessageRequest
import dev.agentmesh.gen.agentmesh.v1.SendMessageResponse
import dev.agentmesh.gen.agentmesh.v1.HelloRequest
import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import dev.agentmesh.gen.agentmesh.v1.ListProfilesRequest
import dev.agentmesh.gen.agentmesh.v1.ListSettingsRequest
import dev.agentmesh.gen.agentmesh.v1.Profile
import dev.agentmesh.gen.agentmesh.v1.PairingServiceClient
import dev.agentmesh.gen.agentmesh.v1.RedeemPairingRequest
import dev.agentmesh.gen.agentmesh.v1.MeshServiceClient
import dev.agentmesh.gen.agentmesh.v1.RequestMeta
import dev.agentmesh.gen.agentmesh.v1.ResetSettingRequest
import dev.agentmesh.gen.agentmesh.v1.RevokeSelfRequest
import dev.agentmesh.gen.agentmesh.v1.SetSettingRequest
import dev.agentmesh.gen.agentmesh.v1.SetModeRequest
import dev.agentmesh.gen.agentmesh.v1.SetModeResponse
import dev.agentmesh.gen.agentmesh.v1.Setting
import dev.agentmesh.gen.agentmesh.v1.SubscribeEventsRequest
import dev.agentmesh.gen.agentmesh.v1.SubscribeEventsResponse
import com.google.protobuf.Timestamp
import com.google.protobuf.Value
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.flow
import java.util.UUID
import kotlin.time.Duration.Companion.minutes
import kotlin.time.Duration.Companion.seconds

/** The API major version this app speaks (the daemon's `ProtocolVersion`). */
const val PROTOCOL_VERSION = 1

/** A call that failed, with the ConnectRPC code. */
class ApiException(val code: Code, message: String, cause: Throwable? = null) : Exception(message, cause) {
    /** The host refused the token: retrying with it can't help. */
    val refusedToken: Boolean get() = code == Code.UNAUTHENTICATED || code == Code.PERMISSION_DENIED
}

/**
 * Every call the app makes to a host, by registry method name. `RegistryPinTest` checks that each one is an
 * action a device may call (proto/agentmesh/v1/mesh.proto): the app can do nothing an agent can't do through the
 * same registry.
 */
val UI_ACTIONS = listOf(
    "hello", "subscribeEvents", "listSettings", "listProfiles", "listHosts", "setSetting", "resetSetting", "listMessages", "sendMessage", "approveAgent", "openTerminal",
    "registerPush", "unregisterPush", "testPush", "revokeSelf", "pairBrowser", "createPairing", "updateDaemon",
    "readTranscript", "promptAgent", "switchAgent", "listModelChoices", "routeModel", "listAgents", "listRuns", "listWaiting", "listAgentWaits", "listLeadLastMessages", "listPullRequests", "holdPullRequest", "clearModelHold", "getUsage", "getCost", "getRunOverview",
    "transcribeAudio", "setLanguage", "addRecordingFile", "startRecording", "addRecordingSegment", "finishRecording", "discardRecording", "listRecordings",
    "listPermissions", "decidePermission", "getAgentProgress", "listAgentCommands", "getPromptSuggestion", "addAttachment", "getAttachment",
    "startRun", "spawnAgent", "startSetup", "listProjects", "listPlaces", "checkPlace", "startProject", "listProjectStarts", "endProjectStart", "markRead", "stopAgent", "retireAgent", "renameRun", "stopRun", "deleteRun",
    "listPrompts", "withdrawPrompt", "sendPromptAnyway", "interruptAgent", "previewRewind", "rewindAgent", "listRewinds", "undoRewind", "openShell", "listShells", "closeShell",
    "listAccounts", "addAccount", "updateAccount", "removeAccount", "loginAccount", "setAccountKey", "openSetupTerminal",
    "setMode", "listSchedules", "enableSchedule", "disableSchedule", "deleteSchedule", "listBacklog", "removeBacklogItem", "requestBacklogStart", "listPlugins", "installPlugin", "removePlugin", "resumeAgent", "handOverRun",
    "listKnowledge", "setKnowledgeHost", "setKnowledgeHostOwner", "deleteKnowledgeHost", "setKnowledgeNote", "deleteKnowledgeNote", "listSecrets", "setSecret", "deleteSecret", "setSecretPolicy", "decideSecretUse", "revokeSecretGrant", "listConnectors", "connectConnector", "finishConnector", "disconnectConnector", "renameConnectorAccount", "setConnectorAccess", "listConnectorRequests", "decideConnectorRequest", "disallowConnector", "getGuidance", "guidanceLog", "setGuidance", "revertGuidance",
)

/** What a terminal stream delivers: frames, then how it ended. */
sealed interface TermEvent {
    class Frame(val frame: TermFrame) : TermEvent

    /** The host closed the stream with [code] (4000 exited, 4001 slow, 4002 shutdown, 4003 bad request). */
    class Closed(val code: Int, val reason: String) : TermEvent

    /** The connection failed or broke. */
    class Failed(val cause: Throwable) : TermEvent
}

/** One terminal stream. [events] ends after a [TermEvent.Closed] or [TermEvent.Failed]. */
interface TerminalSocket {
    val events: ReceiveChannel<TermEvent>
    fun send(frame: TermFrame): Boolean
    fun close()
}

/**
 * What a draft chat's first message starts: SpawnAgent's fields as the apps choose them. [launch] null is unset (the host's own),
 * empty is none. [host] is a paired host's name or id: the worker runs there, in a guest run this run leads.
 */
data class SpawnSpec(
    val runId: String, val repo: String, val slug: String, val role: AgentRole, val kind: String,
    val tier: String = "", val model: String = "", val effort: String = "", val task: String = "", val profile: String = "",
    val plain: Boolean = false, val base: String = "", val launch: List<String>? = null, val group: String = "", val host: String = "",
    /** The account to run on (an added account's id; "" for the CLI's default login). */
    val account: String = "",
    /** A plain agent's first message, sent by the host when the start waited for room. */
    val prompt: String = "",
)

/** The calls themselves, so a test can stand in for a host. [ConnectMeshApi] is the real one. */
interface MeshApi {
    suspend fun hello(): HelloResponse

    /** The event log from [cursor] (a snapshot when null), then live; ends when the stream closes, or throws. */
    fun subscribe(cursor: Cursor?): Flow<SubscribeEventsResponse>

    /** One page of a run's messages, oldest first, after the message with [afterId] (empty: from the start). */
    suspend fun listMessages(runId: String, afterId: String): ListMessagesResponse

    /** The stored message, and the host's reason if it could not resume an agent it was sent to (`resume_error`). */
    suspend fun sendMessage(to: String, type: MessageType, body: String, plan: Boolean = false, tier: String = ""): SendMessageResponse

    /**
     * Approves an agent's plan: it moves to its execution model in the same conversation, or to [model] (and [effort]) when
     * named, or keeps its planning model with [keepModel]; another [kind] hands the plan to a successor there. Returns the
     * stored answer.
     */
    suspend fun approveAgent(agent: String, tier: String = "", kind: String = "", model: String = "", effort: String = "", keepModel: Boolean = false): ApproveAgentResponse

    /**
     * A one-time ticket for an agent's terminal stream: the path to open on the host. With [input] it asks for the input right
     * (the host grants it only to a device that may type, and says so in the attach answer); without, the stream only watches.
     */
    suspend fun openTerminal(agent: String, input: Boolean = false): String

    /** [openTerminal] for a project shell (`ListShells`): a ticket for the shell's own stream, which a device with the input right may type into. */
    suspend fun openShellTerminal(shell: String, input: Boolean = false): String

    /**
     * [openTerminal] for an account's login terminal (`LoginAccount`): the stream that shows the CLI's sign-in, which a
     * device with the input right may type into. Refused for an agent actor and for a terminal the host did not label
     * `kind=account-login`.
     */
    suspend fun openLoginTerminal(login: String, input: Boolean = false): String

    /** Each installed CLI's accounts in pick order, the implicit default account first. */
    suspend fun listAccounts(): List<Account> = emptyList()

    /** Adds an account of [cli]: [name], paid or free, bound by [method] ("home" or "key") and, for OpenCode, [provider]. */
    suspend fun addAccount(cli: String, name: String, paid: Boolean, method: String = "", provider: String = ""): AddAccountResponse =
        error("not supported") // lang:ok: default interface stub

    /** Renames an account, moves it in the pick order ([position], 1 first; 0 keeps it), or marks it [plan]. */
    suspend fun updateAccount(cli: String, id: String, name: String = "", position: Int = 0, plan: AccountPlan = AccountPlan.ACCOUNT_PLAN_UNSPECIFIED): Account =
        error("not supported") // lang:ok: default interface stub

    /** Removes an account and its private dir; refused while an agent is bound to it, the refusal naming them ([RemoveAccountResponse.inUseList]). */
    suspend fun removeAccount(cli: String, id: String): RemoveAccountResponse = error("not supported") // lang:ok: default interface stub

    /** Logs an account's CLI in, in a daemon terminal: the answer names the terminal and the first https URL its screen showed. */
    suspend fun loginAccount(cli: String, id: String): LoginAccountResponse = error("not supported") // lang:ok: default interface stub

    /** Runs a vendor's install or login command ([target]: a CLI or `git`) in a terminal; asked again, the one that runs. */
    suspend fun openSetupTerminal(target: String, step: SetupStep): OpenSetupTerminalResponse = error("not supported") // lang:ok: default interface stub

    /** Stores an account's API key, which the host checks before saving when the provider has a check; never returned. */
    suspend fun setAccountKey(cli: String, id: String, key: String): Account = error("not supported") // lang:ok: default interface stub

    /** Starts a plain login shell in a project's folder on the host (a path it knows, or a folder name of its `repos.dir`), or with [group] (a name of `projects.groups`, and no repo) in that super project's own folder; it outlives the app. */
    suspend fun openShell(repo: String, group: String = ""): Shell

    /** The host's project shells, oldest first. */
    suspend fun listShells(): List<Shell>

    /** Ends a shell (SIGHUP, as closing a terminal window does); the host forgets it. */
    suspend fun closeShell(id: String)

    /** The terminal stream at [path] (from [openTerminal]): a WebSocket of binary `TermFrame`s, both ways. */
    fun connectTerminal(path: String): TerminalSocket

    /** Revokes this device's own pairing on the host: its token stops working there, and its streams are closed. */
    suspend fun revokeSelf()

    /**
     * Signs a browser in to the host through its relay ([PairBrowserRequest], docs/relay.md "Pairing drops"): an empty
     * [code] makes one for the browser to enter, a browser's code approves that browser.
     */
    suspend fun pairBrowser(code: String, readOnly: Boolean): dev.agentmesh.gen.agentmesh.v1.PairBrowserResponse =
        throw UnsupportedOperationException("pairBrowser")

    /** Makes a one-time link that pairs another device with the host, valid for [ttlSeconds]. */
    suspend fun createPairing(name: String, readOnly: Boolean, ttlSeconds: Long): dev.agentmesh.gen.agentmesh.v1.CreatePairingResponse =
        throw UnsupportedOperationException("createPairing")

    suspend fun listSettings(prefix: String = ""): List<Setting>

    /** The host's agent profiles: the built-in tiers, the user's and plugins'. */
    suspend fun listProfiles(): List<Profile> = emptyList()

    /** The hosts paired to this one, newest first (a phone picks where a worker runs). */
    suspend fun listHosts(): List<Host> = emptyList()
    suspend fun setSetting(key: String, value: Value): Setting
    suspend fun resetSetting(key: String): Setting

    /** What holds memory on the host's computer for its local models, and the question up about it. */
    suspend fun localMemory(): GetLocalMemoryResponse = GetLocalMemoryResponse.getDefaultInstance()

    /** The person's answer about it. */
    suspend fun setLocalMemory(request: SetLocalMemoryRequest.Builder) {}

    /** Asks a released, service-managed host about a newer version ([check]) or installs it ([force] skips waiting for idle agents); meshd restarts itself. */
    suspend fun updateDaemon(check: Boolean = false, force: Boolean = false): UpdateDaemonResponse

    /** Gives the host this device's UnifiedPush endpoint and its WebPush keys (base64url), so it pushes here, and the kinds of notice this device chose to be pushed ([events]; none follows the host's list). */
    suspend fun registerPush(endpoint: String, p256dh: String, auth: String, events: List<String> = emptyList()): PushRegistration

    /** Tells the host to stop pushing to this device. Returns whether it had an endpoint. */
    suspend fun unregisterPush(): Boolean

    /** Has the host send this device a test push now; throws with the push service's error when it fails. */
    suspend fun testPush(): PushRegistration

    /**
     * A page of an agent's conversation (its CLI's record). [offset] is a position from a previous answer, -1 the end; with
     * [backward] the entries before it, else after it.
     */
    suspend fun readTranscript(agent: String, offset: Long, backward: Boolean): ReadTranscriptResponse

    /**
     * Types [text] into the running agent as the user would. The host types it at once when the agent can take it, else
     * queues it (the answer: the queued prompt, typed at its next idle and withdrawable until then); null when typed.
     * With [sendNow] the host puts it in ahead of the turn (Claude's send-now chord, which sends its running commands to the
     * background and cuts the reply in progress; agy's Alt+M, which joins the turn; OpenCode has its turn interrupted first)
     * or, where it can't (a draft in the box, someone typing, a prompt waiting, a start, a CLI with no key), queues it.
     */
    /** [composed]: the words are the app's, on a tap, which the host does not count as written by the user. */
    suspend fun promptAgent(agent: String, text: String, sendNow: Boolean = false, composed: Boolean = false): QueuedPrompt?

    /** The prompts waiting to be typed into the agent, oldest first (the order they are typed in). */
    suspend fun listPrompts(agent: String): List<QueuedPrompt>

    /** Takes back a queued prompt before it is typed (the newest when [promptId] is empty); null when there was none. */
    suspend fun withdrawPrompt(agent: String, promptId: String = ""): QueuedPrompt?

    /**
     * Types a held prompt now over the draft in the agent's input box: [draft] is the text the user was shown (`heldText`) and
     * confirmed. The host refuses when the box holds anything else by now, when someone types in the terminal, or when the agent
     * is not at its prompt. Returns the draft that was cleared.
     */
    suspend fun sendPromptAnyway(agent: String, promptId: String, draft: String): String

    /** Interrupts the agent's turn, as Esc does in its terminal; true once it was seen back at its prompt. */
    suspend fun interruptAgent(agent: String): Boolean

    /** What going back to before a prompt (a transcript entry's id and time) would change. Changes nothing. */
    suspend fun previewRewind(agent: String, entry: String, at: Timestamp?): PreviewRewindResponse

    /** Takes an agent back to before a prompt: its conversation, whose text comes back, its files, or both; [include]: files also changed outside its turns. */
    suspend fun rewindAgent(agent: String, entry: String, what: RewindWhat, at: Timestamp?, include: List<String>): RewindAgentResponse

    /** The times an agent was taken back, oldest first. */
    suspend fun listRewinds(agent: String): List<Rewind>

    /** Puts back what a rewind took. */
    suspend fun undoRewind(agent: String, rewind: String): UndoRewindResponse

    /**
     * Reopens the agent's conversation on another tier, a model, or an effort alone; the host's refusal says why not.
     * Another `kind` hands the work to a successor on that CLI: a worker's is retired behind it, and a run's lead is
     * replaced by a new lead of the same run, named by the response's `executor`.
     */
    suspend fun switchAgent(agent: String, tier: String = "", model: String = "", effort: String = "", profile: String = "", kind: String = "", account: String = "", now: Boolean = false): SwitchAgentResponse

    /**
     * What the model changer offers (`mesh model-choices`): every CLI's models with pools, efforts and why one can't be
     * picked, what a pick naming no model runs on, and the CLI moves [agent] may make; for a draft, [role] and [repo].
     */
    suspend fun listModelChoices(agent: String = "", role: String = "", repo: String = ""): ListModelChoicesResponse

    /** What a job would run on now, without starting anything (`mesh route`): the same pick a spawn makes. */
    suspend fun routeModel(job: String, repo: String = "", mode: String = "", pace: String = ""): RouteModelResponse = RouteModelResponse.getDefaultInstance()

    /** Every agent as the host derives it now (a quiet agent shows as unknown only here). */
    suspend fun listAgents(): List<Agent>

    /** The agents of one run, a closed one too (a fake that doesn't need it answers none). */
    suspend fun listRunAgents(runId: String): List<Agent> = emptyList()

    /** What waits on the user, as the host says (`mesh waiting`). */
    suspend fun listWaiting(): List<Waiting>

    /** What each idle agent waits on (its background job, a wait it declared, an answer owed), as the host says. */
    suspend fun listAgentWaits(): ListAgentWaitsResponse

    /** Each lead's last completed chat entry, as the host says (an older host doesn't know the action). */
    suspend fun listLeadLastMessages(): List<dev.agentmesh.gen.agentmesh.v1.LeadLastMessage> = throw UnsupportedOperationException("listLeadLastMessages")

    /** An agent's progress: its context size and window, and where the host acts on the conversation ([GetAgentProgressResponse.marks]). */
    suspend fun getAgentProgress(agent: String): GetAgentProgressResponse

    /** The commands an agent's CLI accepts when typed at its prompt (`ListAgentCommands`); `supported` is false for a CLI with no list. */
    suspend fun listAgentCommands(agent: String): ListAgentCommandsResponse

    /** Claude Code's suggested next prompt, read from the agent's screen: empty when it shows none. */
    suspend fun getPromptSuggestion(agent: String): String

    /**
     * Stores a file on the agent's host for a prompt to name ([AddAttachment]): [data] at most 10 MB. An image keeps its own
     * extension (png, jpg, jpeg, gif, webp); any other file is kept under [name]. Returns the path the prompt names.
     */
    suspend fun addAttachment(agent: String, name: String, data: ByteArray): String

    /** Reads a stored image attachment of an agent from its host ([GetAttachment]) so another device can render its thumbnail. */
    suspend fun getAttachment(agent: String, path: String): ByteArray = throw UnsupportedOperationException("getAttachment")

    /** A voice message's text from the host's transcription service ([TranscribeAudio]): [data] at most 10 MB, never stored by the host. */
    suspend fun transcribeAudio(name: String, data: ByteArray, language: String = "", agentId: String = "", runId: String = ""): String = throw UnsupportedOperationException("transcribeAudio")

    /**
     * Sets the language the user dictates in for a run ([runId]) or one agent ([agent]): an ISO code, `auto`, or empty to follow
     * the next level up (the agent's run, then the host's `transcribe.dictation_language`). The host answers with an event.
     */
    suspend fun setLanguage(runId: String = "", agent: String = "", language: String): dev.agentmesh.gen.agentmesh.v1.SetLanguageResponse = throw UnsupportedOperationException("setLanguage")

    /** One chunk (at most 10 MB) of an audio file imported into a recording; the last has the host cut it into segments. */
    suspend fun addRecordingFile(id: String, track: RecordingTrack, name: String, offset: Long, data: ByteArray, last: Boolean) {}

    /** Starts a recording on the host ([StartRecording]); returns its id. Its segments follow as [addRecordingSegment]. */
    suspend fun startRecording(title: String, tracks: List<RecordingTrack>): String = throw UnsupportedOperationException("startRecording")

    /** One segment of a recording (at most 10 MB): the host transcribes it at once and deletes its audio. */
    suspend fun addRecordingSegment(id: String, track: RecordingTrack, index: Int, startMs: Long, name: String, data: ByteArray) {}

    /** Ends a recording (or tries a failed one again): the host merges the transcript and opens an agent on it. */
    suspend fun finishRecording(id: String) {}

    /** Throws a recording away: its audio, its transcripts and its folder. */
    suspend fun discardRecording(id: String) {}

    /** The recordings still being captured, transcribed or failed on the host. */
    suspend fun listRecordings(): List<Recording> = emptyList()

    /**
     * One run as the user who comes back to it needs it (the host derives it from stored state; `sinceSeq` is what this
     * device last saw, so the host counts what happened since). A fake that doesn't need it answers an empty overview.
     */
    suspend fun getRunOverview(runId: String, sinceSeq: Long = 0): RunOverview = RunOverview.getDefaultInstance()

    /** The permission prompts the host holds, the user's (a question, a plan, a tool only the user decides) among them. */
    suspend fun listPermissions(): List<PendingPermission>

    /** How a run's held prompts were answered. */
    suspend fun listAnswers(runId: String): List<PermissionAnswer> = emptyList()

    /**
     * Answers a held prompt: allow or deny it (with [why] the agent reads), with [answers] for a question and [mode] for an
     * approved plan ("default" or "acceptEdits"; empty leaves it to the CLI) and [values] for an accepted elicitation (an MCP
     * server's form). Returns the prompt as it stands.
     */
    suspend fun decidePermission(id: String, decision: String, why: String = "", answers: List<PromptAnswer> = emptyList(), mode: String = "", values: List<dev.agentmesh.gen.agentmesh.v1.ElicitationValue> = emptyList()): PendingPermission

    /** The pull requests of the change workers of [runId], from GitHub (the host caches two minutes). */
    suspend fun listPullRequests(runId: String): List<AgentPullRequests>

    /** Holds a PR's merge (or with [release] lets it go); the PR as recorded now, once for each agent that owns it. */
    suspend fun holdPullRequest(url: String, release: Boolean): List<PullRequest>

    suspend fun getUsage(refresh: Boolean = false): GetUsageResponse

    /**
     * Lifts a usage-limit hold now instead of at its reset, for a limit that turned out not to be one: [kind] is the agent
     * kind ("claude", "agy", "opencode" or "copilot") and [model] the model id, a provider group or "*" for every model of
     * the kind; empty lifts every hold of the kind. A device's call: an agent cannot lift its own limit.
     */
    suspend fun clearModelHold(kind: String, model: String = "", account: String = ""): ClearModelHoldResponse = ClearModelHoldResponse.getDefaultInstance()


    /**
     * The mode (`economy`, `balanced` or `quality`) and pace (`patient`, `normal` or `urgent`) of a run or a project, as the host resolves them. [mode] and [pace] are one of those,
     * `inherit` (a run follows its project again), or empty to read/leave as is; [runId] or [repo] says whose.
     */
    suspend fun setMode(mode: String = "", runId: String = "", repo: String = "", pace: String = ""): SetModeResponse

    /** Every run the host keeps, the closed ones too: a snapshot has only the open ones. */
    suspend fun listRuns(): List<Run> = emptyList()

    /** The work the run's lead holds for later (a fake that doesn't need it answers none). */
    suspend fun listBacklog(runId: String): List<BacklogItem> = emptyList()

    /** What starts by itself on the host: its schedules. */
    suspend fun listSchedules(): List<Schedule> = emptyList()

    suspend fun switchSchedule(id: String, on: Boolean) {}

    /** Deletes a schedule with its history; the runs it started stay. */
    suspend fun deleteSchedule(id: String) {}

    /** Drops a held piece of work. */
    suspend fun removeBacklogItem(id: String) {}

    /** Asks the lead to start a held piece of work now; the item as recorded (with when it was asked). */
    suspend fun requestBacklogStart(id: String): BacklogItem = BacklogItem.getDefaultInstance()


    /** The plugins the host loads: built-in and installed. */
    suspend fun listPlugins(): List<Plugin> = emptyList()

    /** Installs a plugin from a git URL (at [ref] when given) or a folder on the host. */
    suspend fun installPlugin(source: String, ref: String = ""): Plugin = Plugin.getDefaultInstance()

    suspend fun removePlugin(name: String) {}

    /** The knowledge store of the host's home (hosts and notes), with where the host stands on it. */
    suspend fun listKnowledge(): ListKnowledgeResponse = ListKnowledgeResponse.getDefaultInstance()

    /** Adds a host to the store, or replaces the whole entry of one that exists. */
    suspend fun setKnowledgeHost(host: KnowledgeHost) {}

    /** Says whether a host of the store is the user's own or an organisation's, leaving the rest of its entry. */
    suspend fun setKnowledgeHostOwner(name: String, owner: KnowledgeOwner, org: String) {}

    suspend fun deleteKnowledgeHost(name: String) {}

    suspend fun setKnowledgeNote(note: KnowledgeNote) {}

    suspend fun deleteKnowledgeNote(name: String) {}

    /** The secrets' metadata: what each is and what may use it, never a value. */
    suspend fun listSecrets(): List<SecretInfo> = emptyList()

    /** Says what may use a secret, on the home host (the whole policy at once). */
    suspend fun setSecretPolicy(request: SetSecretPolicyRequest) {}

    /** Pending secret use requests, on the home host (empty elsewhere). */
    suspend fun listSecretRequests(): List<SecretUseRequest> = emptyList()

    /** Approves or declines a pending secret use request, on the home host. */
    suspend fun decideSecretUse(id: String, decline: Boolean = false) {}

    /** Revokes one approved (program, host, dir) pair of a secret, on the home host. */
    suspend fun revokeSecretGrant(name: String, grant: SecretGrant) {}

    /** The user's connected services: which accounts are signed in and which projects may use them, never a sign-in. */
    suspend fun listConnectors(): ListConnectorsResponse = ListConnectorsResponse.getDefaultInstance()

    /** Starts a sign-in: its id, and the page to open. [name] is a new account's name, or one to sign in again. */
    suspend fun connectConnector(provider: String, clientId: String, clientSecret: String, name: String = ""): Pair<String, String> = "" to ""

    /** Finishes a sign-in with the address its browser ended on. */
    suspend fun finishConnector(id: String, url: String): FinishConnectorResponse = FinishConnectorResponse.getDefaultInstance()

    /** Signs an account out, or with [forget] drops it and which projects may use it; returns what the user should know. */
    suspend fun disconnectConnector(provider: String, forget: Boolean = false): String = ""

    suspend fun renameConnectorAccount(account: String, name: String) {}

    /** Says what one project's agents may do as an account, or takes it away from them; returns what the user should know. */
    suspend fun setConnectorAccess(request: SetConnectorAccessRequest.Builder): String = ""

    /** The calls of this host's agents that wait for the user. */
    suspend fun listConnectorRequests(): List<ConnectorRequest> = emptyList()

    /** Makes a waiting call, once, or drops it; [forAgent] also lets its agent keep changing that one shared file. */
    suspend fun decideConnectorRequest(id: String, decline: Boolean = false, forAgent: Boolean = false, forProject: Boolean = false, forEveryProject: Boolean = false): String = ""

    /** Takes back a permission to act without asking. */
    suspend fun disallowConnector(id: String): String = ""

    /** Every scope of the user's guidance (the user only): `all`, `group:<name>`, `repo:<key>`. */
    suspend fun listGuidance(): List<GuidanceNote> = emptyList()

    /** A scope's versions, newest first; the first one's text is the guidance now. */
    suspend fun guidanceLog(scope: String): List<GuidanceVersion> = emptyList()

    /** Replaces a scope's guidance (empty clears it); false when it was that text already (no version made). */
    suspend fun setGuidance(scope: String, body: String): Boolean = true

    /** Puts a scope back to an earlier version's text, as a new version; false when it was that already. */
    suspend fun revertGuidance(scope: String, version: Long): Boolean = true

    /** Stores or replaces a secret's value (typed in a password field; the host keeps it encrypted and returns none). */
    suspend fun setSecret(name: String, kind: String, about: String, value: String) {}

    suspend fun deleteSecret(name: String) {}

    /** Brings an exited, retired or archived agent back as it was (its worktree is made again from its branch when it was archived). */
    suspend fun resumeAgent(agent: String) {}

    /**
     * Changes who leads a run: hands it [to] another lead, gives it [back] to its own, or answers the take-over it waits on
     * ([decision]: `accept` or `decline`). Returns what the host says about it.
     */
    suspend fun handOverRun(runId: String, to: String = "", back: Boolean = false, decision: String = ""): List<String> = emptyList()

    /** Opens a run with a title (a device may start one; its lead is spawned into it next). */
    suspend fun startRun(title: String): Run

    /** [startRun] with the title left to the host: it names the run from the first message once it has read it (`auto_title`). */
    suspend fun startRun(title: String, autoTitle: Boolean): Run = startRun(title)

    /**
     * Starts the first-run setup assistant on [kind] (empty: the first CLI that can run here), or says it already runs
     * (`already_running`): its agent and run. A setup already running on another CLI is retired and started again on this one.
     */
    suspend fun startSetup(kind: String = ""): StartSetupResponse = error("not supported") // lang:ok: default interface stub

    /**
     * Starts an agent in a new git worktree of [repo] on a branch of [runId]: a lead or a worker, of [kind] (a CLI), on a [tier]
     * or a named [model] (a worker always has one of the two), given [task] as its first message once ready.
     */
    suspend fun spawnAgent(runId: String, repo: String, slug: String, role: AgentRole, kind: String, tier: String, model: String, task: String, profile: String = "", plain: Boolean = false, account: String = ""): SpawnAgentResponse

    /** [spawnAgent] with everything a draft chat chooses: effort, a branch to start from, launch arguments and a super project. */
    suspend fun spawn(s: SpawnSpec): SpawnAgentResponse = spawnAgent(s.runId, s.repo, s.slug, s.role, s.kind, s.tier, s.model, s.task, s.profile, s.plain, s.account)

    /** Restarts a live agent in the same conversation with these launch arguments (`SwitchAgent.launch`; empty clears them). */
    suspend fun restartWith(agent: String, launch: List<String>): SwitchAgentResponse = error("not supported") // lang:ok: default interface stub

    /** The repos the host knows (its `repos.dir` folders and where agents worked), with their branches. */
    suspend fun listProjects(): List<Project>

    /** Where a lead could work, by what was typed: the host's own repos and folders, or ([github]) the user's repos there. */
    suspend fun listPlaces(query: String, github: Boolean): ListPlacesResponse = error("not supported") // lang:ok: default interface stub

    /** What starting in a place would do, before anything is done: a [path] of the host, a [url] to clone, or (neither) a new project; [github] also checks its name on GitHub. */
    suspend fun checkPlace(path: String = "", url: String = "", name: String = "", task: String = "", github: Boolean = false): CheckPlaceResponse = error("not supported") // lang:ok: default interface stub

    /** Makes a place a project (cloned, created, or given its first commit, whose [seen] list the user saw) and starts [lead] in it; a new project also goes to a private GitHub repo when [github], in [expectedPath] that was shown. */
    suspend fun startProject(path: String, url: String, name: String, seen: String, lead: SpawnSpec, github: Boolean = false, expectedPath: String = ""): ProjectStart = error("not supported") // lang:ok: default interface stub

    suspend fun listProjectStarts(): List<ProjectStart> = error("not supported") // lang:ok: default interface stub

    /** Cancels a start at work or forgets a failed one, and stops its empty run. */
    suspend fun endProjectStart(id: String, keepRun: Boolean = false) { error("not supported") } // lang:ok: default interface stub

    /** Notes how far the user has read, for all their devices: a run's news, or (no run) the notices. */
    suspend fun markRead(runId: String, seq: Long) {}

    /** These notices were opened or cleared. */
    suspend fun markNotices(seqs: List<Long>) {}

    /** These were seen, not read: they stay unread, and other devices take their system notifications down. */
    suspend fun markSeen(seqs: List<Long>) {}

    /** What `mesh cost` prints: for a run, or (with [since], a span back from now such as `7d`) a window. */
    suspend fun getCost(runId: String = "", since: String = "", agents: Boolean = false): GetCostResponse

    /** Stops an agent's process (its whole process group). Its worktree and branch stay. */
    suspend fun stopAgent(agent: String)

    /** Stops an agent on purpose and keeps its branch: a message to it, or a resume, brings it back. Returns what it leaves undone (a warning). */
    suspend fun retireAgent(agent: String): List<String>

    /** Gives a run another title. */
    suspend fun renameRun(runId: String, title: String)

    /** Closes a run: its agents are retired and their finished worktrees go. Returns what the run leaves undone (a warning). */
    suspend fun stopRun(runId: String): List<String>

    /** Deletes an ended run: the host forgets its agents, messages and files. Returns what stayed on disk (a worktree or branch with work). */
    suspend fun deleteRun(runId: String): List<String>
}

/** A write's idempotency and expiry, [nowMs] being the host's time: a retried or delayed call neither runs twice nor runs late. */
fun newMeta(nowMs: Long = System.currentTimeMillis(), ttlMs: Long = 60_000): RequestMeta {
    val at = nowMs + ttlMs
    return RequestMeta.newBuilder()
        .setMutationId(UUID.randomUUID().toString())
        .setExpiresAt(Timestamp.newBuilder().setSeconds(at / 1000).setNanos(((at % 1000) * 1_000_000).toInt()))
        .build()
}

private const val PAGE = 500

class ConnectMeshApi(private val connection: Connection, private val clientName: String = "agent-mesh-android") : MeshApi {
    private val service = MeshServiceClient(
        ProtocolClient(
            ConnectOkHttpClient(connection.http),
            ProtocolClientConfig(
                host = connection.baseUrl,
                serializationStrategy = GoogleJavaLiteProtobufStrategy(),
                networkProtocol = NetworkProtocol.CONNECT,
                // A call is bounded; the event stream isn't (HostConnection's heartbeat is what notices a dead one).
                timeoutOracle = simpleTimeouts(unaryTimeout = 10.seconds, streamTimeout = null),
            ),
        ),
    )

    // The voice and recording calls carry megabytes of audio and the host transcribes before it answers: they get minutes, not seconds.
    private val slowService = MeshServiceClient(
        ProtocolClient(
            ConnectOkHttpClient(connection.http),
            ProtocolClientConfig(
                host = connection.baseUrl,
                serializationStrategy = GoogleJavaLiteProtobufStrategy(),
                networkProtocol = NetworkProtocol.CONNECT,
                timeoutOracle = simpleTimeouts(unaryTimeout = 5.minutes, streamTimeout = null),
            ),
        ),
    )

    private fun <T> ResponseMessage<T>.ok(): T = when (this) {
        is ResponseMessage.Success -> message
        // Every host's refusal of a late write starts alike.
        is ResponseMessage.Failure -> throw if (cause.code == Code.FAILED_PRECONDITION && cause.message.orEmpty().contains("request expired")) {
            ApiException(cause.code, t("This reached the computer too late, or its clock and this device’s differ. Nothing was done: try again. If it keeps happening, turn on automatic date and time on both."), cause)
        } else ApiException(cause.code, cause.message ?: cause.code.name.lowercase(), cause)
    }

    /** How far the host's clock is ahead of ours, by its last `Hello`: it checks a write's expiry by its own. */
    @Volatile private var skewMs = 0L

    private fun newMeta(ttlMs: Long = 60_000) = newMeta(System.currentTimeMillis() + skewMs, ttlMs)

    override suspend fun hello(): HelloResponse {
        val asked = System.currentTimeMillis()
        val hello = service.hello(HelloRequest.newBuilder().setClient(clientName).setProtocolVersion(PROTOCOL_VERSION).build()).ok()
        val now = System.currentTimeMillis()
        // Not of an answer that waited while the phone slept.
        if (hello.hasServerTime() && now - asked in 0..10_000) skewMs = hello.serverTime.seconds * 1000 + hello.serverTime.nanos / 1_000_000 - now
        return hello
    }

    override fun subscribe(cursor: Cursor?): Flow<SubscribeEventsResponse> = flow {
        val stream = service.subscribeEvents()
        try {
            // Also the ephemeral activity frames (the tool an agent runs now), which the live dock and the rows show.
            val req = SubscribeEventsRequest.newBuilder().setActivity(true).apply { if (cursor != null) setCursor(cursor) }.build()
            stream.sendAndClose(req).exceptionOrNull()?.let { throw it.asApiException() }
            try {
                for (frame in stream.responseChannel()) emit(frame)
            } catch (e: ConnectException) {
                throw ApiException(e.code, e.message ?: e.code.name.lowercase(), e)
            }
        } finally {
            stream.receiveClose()
        }
    }

    override suspend fun listMessages(runId: String, afterId: String): ListMessagesResponse =
        service.listMessages(ListMessagesRequest.newBuilder().setRunId(runId).setAfterId(afterId).setLimit(PAGE).build()).ok()

    override suspend fun sendMessage(to: String, type: MessageType, body: String, plan: Boolean, tier: String): SendMessageResponse =
        service.sendMessage(SendMessageRequest.newBuilder().setMeta(newMeta()).setTo(to).setType(type).setBody(body).setPlan(plan).setTier(tier).build()).ok()

    override suspend fun approveAgent(agent: String, tier: String, kind: String, model: String, effort: String, keepModel: Boolean): ApproveAgentResponse =
        service.approveAgent(ApproveAgentRequest.newBuilder().setMeta(newMeta()).setAgent(agent).setTier(tier).setKind(kind).setModel(model).setEffort(effort).setKeepModel(keepModel).build()).ok()

    override suspend fun openTerminal(agent: String, input: Boolean): String =
        service.openTerminal(OpenTerminalRequest.newBuilder().setAgent(agent).setInput(input).build()).ok().path

    override suspend fun openShellTerminal(shell: String, input: Boolean): String =
        service.openTerminal(OpenTerminalRequest.newBuilder().setShell(shell).setInput(input).build()).ok().path

    override suspend fun openLoginTerminal(login: String, input: Boolean): String =
        service.openTerminal(OpenTerminalRequest.newBuilder().setLogin(login).setInput(input).build()).ok().path

    override suspend fun openShell(repo: String, group: String): Shell =
        service.openShell(OpenShellRequest.newBuilder().setMeta(newMeta()).setRepo(repo).setGroup(group).build()).ok().shell

    override suspend fun listShells(): List<Shell> = service.listShells(ListShellsRequest.getDefaultInstance()).ok().shellsList

    override suspend fun closeShell(id: String) {
        service.closeShell(CloseShellRequest.newBuilder().setMeta(newMeta()).setId(id).build()).ok()
    }

    override fun connectTerminal(path: String): TerminalSocket = OkHttpTerminalSocket(connection, path)

    override suspend fun revokeSelf() {
        service.revokeSelf(RevokeSelfRequest.newBuilder().setMeta(newMeta()).build()).ok()
    }

    override suspend fun pairBrowser(code: String, readOnly: Boolean): dev.agentmesh.gen.agentmesh.v1.PairBrowserResponse =
        service.pairBrowser(dev.agentmesh.gen.agentmesh.v1.PairBrowserRequest.newBuilder().setMeta(newMeta()).setCode(code).setReadOnly(readOnly).build()).ok()

    override suspend fun createPairing(name: String, readOnly: Boolean, ttlSeconds: Long): dev.agentmesh.gen.agentmesh.v1.CreatePairingResponse =
        service.createPairing(dev.agentmesh.gen.agentmesh.v1.CreatePairingRequest.newBuilder().setMeta(newMeta()).setName(name).setReadOnly(readOnly).setTtlSeconds(ttlSeconds).build()).ok()

    override suspend fun listSettings(prefix: String): List<Setting> =
        service.listSettings(ListSettingsRequest.newBuilder().setPrefix(prefix).build()).ok().settingsList

    override suspend fun listProfiles(): List<Profile> =
        service.listProfiles(ListProfilesRequest.newBuilder().build()).ok().profilesList

    override suspend fun listHosts(): List<Host> =
        service.listHosts(ListHostsRequest.newBuilder().build()).ok().hostsList

    override suspend fun setSetting(key: String, value: Value): Setting =
        service.setSetting(SetSettingRequest.newBuilder().setMeta(newMeta()).setKey(key).setValue(value).build()).ok().setting

    override suspend fun resetSetting(key: String): Setting =
        service.resetSetting(ResetSettingRequest.newBuilder().setMeta(newMeta()).setKey(key).build()).ok().setting

    override suspend fun localMemory(): GetLocalMemoryResponse = service.getLocalMemory(GetLocalMemoryRequest.getDefaultInstance()).ok()

    override suspend fun setLocalMemory(request: SetLocalMemoryRequest.Builder) {
        service.setLocalMemory(request.setMeta(newMeta()).build()).ok()
    }

    override suspend fun updateDaemon(check: Boolean, force: Boolean): UpdateDaemonResponse =
        service.updateDaemon(UpdateDaemonRequest.newBuilder().setMeta(newMeta()).setCheck(check).setForce(force).build()).ok()

    override suspend fun registerPush(endpoint: String, p256dh: String, auth: String, events: List<String>): PushRegistration =
        service.registerPush(RegisterPushRequest.newBuilder().setMeta(newMeta()).setEndpoint(endpoint).setP256Dh(p256dh).setAuth(auth).addAllEvents(events).build()).ok().registration

    override suspend fun unregisterPush(): Boolean =
        service.unregisterPush(UnregisterPushRequest.newBuilder().setMeta(newMeta()).build()).ok().removed

    override suspend fun testPush(): PushRegistration =
        service.testPush(TestPushRequest.newBuilder().setMeta(newMeta()).build()).ok().registration

    override suspend fun readTranscript(agent: String, offset: Long, backward: Boolean): ReadTranscriptResponse =
        service.readTranscript(ReadTranscriptRequest.newBuilder().setAgent(agent).setOffset(offset).setBackward(backward).build()).ok()

    override suspend fun promptAgent(agent: String, text: String, sendNow: Boolean, composed: Boolean): QueuedPrompt? {
        val res = service.promptAgent(PromptAgentRequest.newBuilder().setMeta(newMeta()).setAgent(agent).setText(text).setSendNow(sendNow).setComposed(composed).build()).ok()
        return if (res.hasQueued()) res.queued else null
    }

    override suspend fun listPrompts(agent: String): List<QueuedPrompt> =
        service.listPrompts(ListPromptsRequest.newBuilder().setAgent(agent).build()).ok().promptsList

    override suspend fun withdrawPrompt(agent: String, promptId: String): QueuedPrompt? {
        val res = service.withdrawPrompt(WithdrawPromptRequest.newBuilder().setMeta(newMeta()).setAgent(agent).setPromptId(promptId).build()).ok()
        return if (res.hasPrompt()) res.prompt else null
    }

    override suspend fun sendPromptAnyway(agent: String, promptId: String, draft: String): String =
        service.sendPromptAnyway(SendPromptAnywayRequest.newBuilder().setMeta(newMeta()).setAgent(agent).setPromptId(promptId).setDraft(draft).build()).ok().discarded

    override suspend fun interruptAgent(agent: String): Boolean =
        service.interruptAgent(InterruptAgentRequest.newBuilder().setMeta(newMeta()).setAgent(agent).build()).ok().stopped

    override suspend fun previewRewind(agent: String, entry: String, at: Timestamp?): PreviewRewindResponse {
        val req = PreviewRewindRequest.newBuilder().setAgent(agent).setEntryId(entry)
        if (at != null) req.setAt(at)
        return service.previewRewind(req.build()).ok()
    }

    override suspend fun rewindAgent(agent: String, entry: String, what: RewindWhat, at: Timestamp?, include: List<String>): RewindAgentResponse {
        val req = RewindAgentRequest.newBuilder().setMeta(newMeta()).setAgent(agent).setEntryId(entry).setWhat(what).addAllInclude(include)
        if (at != null) req.setAt(at)
        return service.rewindAgent(req.build()).ok()
    }

    override suspend fun listRewinds(agent: String): List<Rewind> =
        service.listRewinds(ListRewindsRequest.newBuilder().setAgent(agent).build()).ok().rewindsList

    override suspend fun undoRewind(agent: String, rewind: String): UndoRewindResponse =
        service.undoRewind(UndoRewindRequest.newBuilder().setMeta(newMeta()).setAgent(agent).setRewindId(rewind).build()).ok()

    override suspend fun switchAgent(agent: String, tier: String, model: String, effort: String, profile: String, kind: String, account: String, now: Boolean): SwitchAgentResponse =
        service.switchAgent(SwitchAgentRequest.newBuilder().setMeta(newMeta()).setAgent(agent).setTier(tier).setModel(model).setEffort(effort).setProfile(profile).setKind(kind).setAccount(account).setNow(now).build()).ok()

    override suspend fun listModelChoices(agent: String, role: String, repo: String): ListModelChoicesResponse =
        service.listModelChoices(ListModelChoicesRequest.newBuilder().setAgent(agent).setRole(role).setRepo(repo).build()).ok()

    override suspend fun routeModel(job: String, repo: String, mode: String, pace: String): RouteModelResponse =
        service.routeModel(RouteModelRequest.newBuilder().setJob(job).setRepo(repo).setMode(mode).setPace(pace).build()).ok()

    override suspend fun listAgents(): List<Agent> = service.listAgents(ListAgentsRequest.getDefaultInstance()).ok().agentsList

    override suspend fun listRunAgents(runId: String): List<Agent> = service.listAgents(ListAgentsRequest.newBuilder().setRunId(runId).build()).ok().agentsList

    override suspend fun listWaiting(): List<Waiting> = service.listWaiting(ListWaitingRequest.getDefaultInstance()).ok().waitingList

    override suspend fun listAgentWaits(): ListAgentWaitsResponse =
        service.listAgentWaits(ListAgentWaitsRequest.getDefaultInstance()).ok()

    override suspend fun listLeadLastMessages(): List<dev.agentmesh.gen.agentmesh.v1.LeadLastMessage> =
        service.listLeadLastMessages(dev.agentmesh.gen.agentmesh.v1.ListLeadLastMessagesRequest.getDefaultInstance()).ok().messagesList

    override suspend fun getAgentProgress(agent: String): GetAgentProgressResponse =
        service.getAgentProgress(GetAgentProgressRequest.newBuilder().setAgent(agent).build()).ok()

    override suspend fun listAgentCommands(agent: String): ListAgentCommandsResponse =
        service.listAgentCommands(ListAgentCommandsRequest.newBuilder().setAgent(agent).build()).ok()

    override suspend fun getPromptSuggestion(agent: String): String =
        service.getPromptSuggestion(GetPromptSuggestionRequest.newBuilder().setAgent(agent).build()).ok().text

    override suspend fun addAttachment(agent: String, name: String, data: ByteArray): String =
        service.addAttachment(
            AddAttachmentRequest.newBuilder().setMeta(newMeta()).setAgent(agent).setName(name)
                .setData(com.google.protobuf.ByteString.copyFrom(data)).build(),
        ).ok().path

    override suspend fun getAttachment(agent: String, path: String): ByteArray =
        service.getAttachment(
            GetAttachmentRequest.newBuilder().setAgent(agent).setPath(path).build(),
        ).ok().data.toByteArray()

    override suspend fun transcribeAudio(name: String, data: ByteArray, language: String, agentId: String, runId: String): String =
        slowService.transcribeAudio(
            TranscribeAudioRequest.newBuilder().setName(name).setData(com.google.protobuf.ByteString.copyFrom(data))
                .setLanguage(language).setAgentId(agentId).setRunId(runId).build(),
        ).ok().text

    override suspend fun setLanguage(runId: String, agent: String, language: String): dev.agentmesh.gen.agentmesh.v1.SetLanguageResponse =
        service.setLanguage(dev.agentmesh.gen.agentmesh.v1.SetLanguageRequest.newBuilder().setMeta(newMeta()).setRunId(runId).setAgent(agent).setLanguage(language).build()).ok()

    override suspend fun addRecordingFile(id: String, track: RecordingTrack, name: String, offset: Long, data: ByteArray, last: Boolean) {
        slowService.addRecordingFile(
            dev.agentmesh.gen.agentmesh.v1.AddRecordingFileRequest.newBuilder().setMeta(newMeta(ttlMs = 9 * 60_000L)).setId(id).setTrack(track).setName(name)
                .setOffset(offset).setData(com.google.protobuf.ByteString.copyFrom(data)).setLast(last).build(),
        ).ok()
    }

    override suspend fun startRecording(title: String, tracks: List<RecordingTrack>): String =
        service.startRecording(StartRecordingRequest.newBuilder().setMeta(newMeta()).setTitle(title).addAllTracks(tracks).build()).ok().recording.id

    override suspend fun addRecordingSegment(id: String, track: RecordingTrack, index: Int, startMs: Long, name: String, data: ByteArray) {
        slowService.addRecordingSegment(
            AddRecordingSegmentRequest.newBuilder().setMeta(newMeta(ttlMs = 9 * 60_000L)).setId(id).setTrack(track).setIndex(index).setStartMs(startMs).setName(name)
                .setData(com.google.protobuf.ByteString.copyFrom(data)).build(),
        ).ok()
    }

    override suspend fun finishRecording(id: String) {
        service.finishRecording(FinishRecordingRequest.newBuilder().setMeta(newMeta()).setId(id).build()).ok()
    }

    override suspend fun discardRecording(id: String) {
        service.discardRecording(DiscardRecordingRequest.newBuilder().setMeta(newMeta()).setId(id).build()).ok()
    }

    override suspend fun listRecordings(): List<Recording> = service.listRecordings(ListRecordingsRequest.getDefaultInstance()).ok().recordingsList

    override suspend fun getRunOverview(runId: String, sinceSeq: Long): RunOverview =
        service.getRunOverview(GetRunOverviewRequest.newBuilder().setRunId(runId).setSinceSeq(sinceSeq).build()).ok().overview

    override suspend fun listPermissions(): List<PendingPermission> =
        service.listPermissions(ListPermissionsRequest.getDefaultInstance()).ok().permissionsList

    override suspend fun listAnswers(runId: String): List<PermissionAnswer> =
        service.listPermissions(ListPermissionsRequest.newBuilder().setRunId(runId).setAnswered(true).build()).ok().answersList

    override suspend fun decidePermission(id: String, decision: String, why: String, answers: List<PromptAnswer>, mode: String, values: List<dev.agentmesh.gen.agentmesh.v1.ElicitationValue>): PendingPermission =
        service.decidePermission(
            DecidePermissionRequest.newBuilder().setMeta(newMeta()).setId(id).setDecision(decision).setWhy(why)
                .addAllAnswers(answers).setMode(mode).addAllValues(values).build(),
        ).ok().permission

    override suspend fun listPullRequests(runId: String): List<AgentPullRequests> =
        service.listPullRequests(ListPullRequestsRequest.newBuilder().setRunId(runId).build()).ok().agentsList

    override suspend fun holdPullRequest(url: String, release: Boolean): List<PullRequest> =
        service.holdPullRequest(HoldPullRequestRequest.newBuilder().setMeta(newMeta()).setUrl(url).setRelease(release).build()).ok().pullRequestsList

    override suspend fun getUsage(refresh: Boolean): GetUsageResponse = service.getUsage(GetUsageRequest.newBuilder().setRefresh(refresh).build()).ok()

    override suspend fun clearModelHold(kind: String, model: String, account: String): ClearModelHoldResponse =
        service.clearModelHold(ClearModelHoldRequest.newBuilder().setMeta(newMeta()).setKind(kind).setModel(model).setAccount(account).build()).ok()

    override suspend fun listAccounts(): List<Account> = service.listAccounts(ListAccountsRequest.getDefaultInstance()).ok().accountsList

    override suspend fun addAccount(cli: String, name: String, paid: Boolean, method: String, provider: String): AddAccountResponse =
        service.addAccount(
            AddAccountRequest.newBuilder().setMeta(newMeta()).setCli(cli).setName(name).setPaid(paid).setMethod(method).setProvider(provider).build(),
        ).ok()

    override suspend fun updateAccount(cli: String, id: String, name: String, position: Int, plan: AccountPlan): Account =
        service.updateAccount(
            UpdateAccountRequest.newBuilder().setMeta(newMeta()).setCli(cli).setId(id).setName(name).setPosition(position).setPlan(plan).build(),
        ).ok().account

    override suspend fun removeAccount(cli: String, id: String): RemoveAccountResponse =
        service.removeAccount(RemoveAccountRequest.newBuilder().setMeta(newMeta()).setCli(cli).setId(id).build()).ok()

    override suspend fun openSetupTerminal(target: String, step: SetupStep): OpenSetupTerminalResponse =
        service.openSetupTerminal(OpenSetupTerminalRequest.newBuilder().setMeta(newMeta()).setTarget(target).setStep(step).build()).ok()

    override suspend fun loginAccount(cli: String, id: String): LoginAccountResponse =
        service.loginAccount(LoginAccountRequest.newBuilder().setMeta(newMeta()).setCli(cli).setId(id).build()).ok()

    override suspend fun setAccountKey(cli: String, id: String, key: String): Account =
        service.setAccountKey(SetAccountKeyRequest.newBuilder().setMeta(newMeta()).setCli(cli).setId(id).setKey(key).build()).ok().account


    override suspend fun setMode(mode: String, runId: String, repo: String, pace: String): SetModeResponse =
        service.setMode(SetModeRequest.newBuilder().setMeta(newMeta()).setMode(mode).setPace(pace).setRunId(runId).setRepo(repo).build()).ok()

    override suspend fun getCost(runId: String, since: String, agents: Boolean): GetCostResponse =
        service.getCost(GetCostRequest.newBuilder().setRunId(runId).setSince(since).setAgents(agents).build()).ok()

    override suspend fun startRun(title: String): Run = service.startRun(StartRunRequest.newBuilder().setMeta(newMeta()).setTitle(title).build()).ok().run

    override suspend fun startRun(title: String, autoTitle: Boolean): Run = service.startRun(StartRunRequest.newBuilder().setMeta(newMeta()).setTitle(title).setAutoTitle(autoTitle).build()).ok().run

    override suspend fun startSetup(kind: String): StartSetupResponse = service.startSetup(StartSetupRequest.newBuilder().setMeta(newMeta()).setKind(kind).build()).ok()

    override suspend fun spawn(s: SpawnSpec): SpawnAgentResponse =
        service.spawnAgent(spawnRequest(s).setMeta(newMeta()).build()).ok()

    private fun spawnRequest(s: SpawnSpec): SpawnAgentRequest.Builder =
            SpawnAgentRequest.newBuilder().setRunId(s.runId).setRepo(s.repo).setSlug(s.slug).setRole(s.role).setKind(s.kind)
                .setTier(s.tier).setModel(s.model).setEffort(s.effort).setTask(s.task).setProfile(s.profile).setPlain(s.plain).setBase(s.base).setGroup(s.group).setHost(s.host).setAccount(s.account)
                .setWait(true).setPrompt(s.prompt)
                .also { b -> s.launch?.let { b.setLaunch(LaunchArgs.newBuilder().addAllArgs(it).build()) } }

    override suspend fun listPlaces(query: String, github: Boolean): ListPlacesResponse =
        service.listPlaces(ListPlacesRequest.newBuilder().setQuery(query).setSource(if (github) PlaceSource.PLACE_SOURCE_GITHUB else PlaceSource.PLACE_SOURCE_HOST).build()).ok()

    override suspend fun checkPlace(path: String, url: String, name: String, task: String, github: Boolean): CheckPlaceResponse =
        service.checkPlace(CheckPlaceRequest.newBuilder().setPath(path).setUrl(url).setName(name).setTask(task).setGithub(github).build()).ok()

    override suspend fun startProject(path: String, url: String, name: String, seen: String, lead: SpawnSpec, github: Boolean, expectedPath: String): ProjectStart =
        service.startProject(
            StartProjectRequest.newBuilder().setMeta(newMeta()).setPath(path).setUrl(url).setName(name).setFirstCommitSeen(seen)
                .setGithub(github).setExpectedPath(expectedPath).setLead(spawnRequest(lead)).build(),
        ).ok().start

    override suspend fun listProjectStarts(): List<ProjectStart> = service.listProjectStarts(ListProjectStartsRequest.getDefaultInstance()).ok().startsList

    override suspend fun markRead(runId: String, seq: Long) {
        service.markRead(MarkReadRequest.newBuilder().setMeta(newMeta()).setRunId(runId).setSeq(seq).build()).ok()
    }

    override suspend fun markNotices(seqs: List<Long>) {
        service.markRead(MarkReadRequest.newBuilder().setMeta(newMeta()).addAllNotices(seqs).build()).ok()
    }

    override suspend fun markSeen(seqs: List<Long>) {
        service.markRead(MarkReadRequest.newBuilder().setMeta(newMeta()).addAllSeen(seqs).build()).ok()
    }

    override suspend fun endProjectStart(id: String, keepRun: Boolean) {
        service.endProjectStart(EndProjectStartRequest.newBuilder().setMeta(newMeta()).setId(id).setKeepRun(keepRun).build()).ok()
    }

    override suspend fun restartWith(agent: String, launch: List<String>): SwitchAgentResponse =
        service.switchAgent(SwitchAgentRequest.newBuilder().setMeta(newMeta()).setAgent(agent).setLaunch(LaunchArgs.newBuilder().addAllArgs(launch).build()).build()).ok()

    override suspend fun spawnAgent(runId: String, repo: String, slug: String, role: AgentRole, kind: String, tier: String, model: String, task: String, profile: String, plain: Boolean, account: String): SpawnAgentResponse =
        service.spawnAgent(
            SpawnAgentRequest.newBuilder().setMeta(newMeta()).setRunId(runId).setRepo(repo).setSlug(slug).setRole(role).setKind(kind)
                .setTier(tier).setModel(model).setTask(task).setProfile(profile).setPlain(plain).setAccount(account).build(),
        ).ok()

    override suspend fun listProjects(): List<Project> = service.listProjects(ListProjectsRequest.getDefaultInstance()).ok().projectsList

    override suspend fun stopAgent(agent: String) {
        service.stopAgent(StopAgentRequest.newBuilder().setMeta(newMeta()).setAgent(agent).build()).ok()
    }

    override suspend fun listRuns(): List<Run> = service.listRuns(ListRunsRequest.newBuilder().setAll(true).build()).ok().runsList

    override suspend fun listBacklog(runId: String): List<BacklogItem> =
        service.listBacklog(ListBacklogRequest.newBuilder().setRunId(runId).build()).ok().itemsList

    override suspend fun listSchedules(): List<Schedule> = service.listSchedules(ListSchedulesRequest.getDefaultInstance()).ok().schedulesList

    override suspend fun switchSchedule(id: String, on: Boolean) {
        if (on) service.enableSchedule(EnableScheduleRequest.newBuilder().setMeta(newMeta()).setId(id).build()).ok()
        else service.disableSchedule(DisableScheduleRequest.newBuilder().setMeta(newMeta()).setId(id).build()).ok()
    }

    override suspend fun deleteSchedule(id: String) {
        service.deleteSchedule(DeleteScheduleRequest.newBuilder().setMeta(newMeta()).setId(id).build()).ok()
    }

    override suspend fun removeBacklogItem(id: String) {
        service.removeBacklogItem(RemoveBacklogItemRequest.newBuilder().setMeta(newMeta()).setId(id).build()).ok()
    }

    override suspend fun requestBacklogStart(id: String): BacklogItem =
        service.requestBacklogStart(RequestBacklogStartRequest.newBuilder().setMeta(newMeta()).setId(id).build()).ok().item


    override suspend fun listPlugins(): List<Plugin> = service.listPlugins(ListPluginsRequest.getDefaultInstance()).ok().pluginsList

    override suspend fun installPlugin(source: String, ref: String): Plugin =
        service.installPlugin(InstallPluginRequest.newBuilder().setMeta(newMeta()).setSource(source).setRef(ref).build()).ok().plugin

    override suspend fun removePlugin(name: String) {
        service.removePlugin(RemovePluginRequest.newBuilder().setMeta(newMeta()).setName(name).build()).ok()
    }

    override suspend fun listKnowledge(): ListKnowledgeResponse = service.listKnowledge(ListKnowledgeRequest.getDefaultInstance()).ok()

    override suspend fun setKnowledgeHost(host: KnowledgeHost) {
        service.setKnowledgeHost(
            SetKnowledgeHostRequest.newBuilder().setMeta(newMeta()).setName(host.name).setAddress(host.address).setPort(host.port).setUser(host.user)
                .setAbout(host.about).addAllServices(host.servicesList).setNotes(host.notes).addAllKinds(host.kindsList)
                // The entry is replaced whole: the projects agents recorded on it go back as they were.
                .addAllProjects(host.projectsList).build(),
        ).ok()
    }

    override suspend fun setKnowledgeHostOwner(name: String, owner: KnowledgeOwner, org: String) {
        service.setKnowledgeHostOwner(SetKnowledgeHostOwnerRequest.newBuilder().setMeta(newMeta()).setName(name).setOwner(owner).setOrg(org).build()).ok()
    }

    override suspend fun deleteKnowledgeHost(name: String) {
        service.deleteKnowledgeHost(DeleteKnowledgeHostRequest.newBuilder().setMeta(newMeta()).setName(name).build()).ok()
    }

    override suspend fun setKnowledgeNote(note: KnowledgeNote) {
        service.setKnowledgeNote(
            SetKnowledgeNoteRequest.newBuilder().setMeta(newMeta()).setName(note.name).setAbout(note.about).setBody(note.body).addAllKinds(note.kindsList).build(),
        ).ok()
    }

    override suspend fun deleteKnowledgeNote(name: String) {
        service.deleteKnowledgeNote(DeleteKnowledgeNoteRequest.newBuilder().setMeta(newMeta()).setName(name).build()).ok()
    }

    override suspend fun listSecrets(): List<SecretInfo> = service.listSecrets(ListSecretsRequest.getDefaultInstance()).ok().secretsList

    override suspend fun setSecretPolicy(request: SetSecretPolicyRequest) {
        service.setSecretPolicy(request.toBuilder().setMeta(newMeta()).build()).ok()
    }

    override suspend fun listSecretRequests(): List<SecretUseRequest> = service.listSecrets(ListSecretsRequest.getDefaultInstance()).ok().requestsList

    override suspend fun decideSecretUse(id: String, decline: Boolean) {
        service.decideSecretUse(DecideSecretUseRequest.newBuilder().setMeta(newMeta()).setId(id).setDecline(decline).build()).ok()
    }

    override suspend fun revokeSecretGrant(name: String, grant: SecretGrant) {
        val b = RevokeSecretGrantRequest.newBuilder().setMeta(newMeta()).setName(name).setHostDaemonId(grant.hostDaemonId)
        // A released-code grant is named by its repo, branch and the program's path inside the repo.
        if (grant.repo.isNotEmpty()) b.setRepo(grant.repo).setBranch(grant.branch).setRepoProgram(grant.program)
        else b.setProgram(grant.program).setDir(grant.dir)
        service.revokeSecretGrant(b.build()).ok()
    }

    override suspend fun listConnectors(): ListConnectorsResponse = service.listConnectors(ListConnectorsRequest.getDefaultInstance()).ok()

    override suspend fun connectConnector(provider: String, clientId: String, clientSecret: String, name: String): Pair<String, String> {
        val r = service.connectConnector(ConnectConnectorRequest.newBuilder().setMeta(newMeta()).setProvider(provider).setClientId(clientId).setClientSecret(clientSecret).setName(name).build()).ok()
        return r.id to r.url
    }

    override suspend fun finishConnector(id: String, url: String): FinishConnectorResponse =
        service.finishConnector(FinishConnectorRequest.newBuilder().setMeta(newMeta()).setId(id).setUrl(url).build()).ok()

    override suspend fun disconnectConnector(provider: String, forget: Boolean): String =
        service.disconnectConnector(DisconnectConnectorRequest.newBuilder().setMeta(newMeta()).setProvider(provider).setForget(forget).build()).ok().note

    override suspend fun renameConnectorAccount(account: String, name: String) {
        service.renameConnectorAccount(RenameConnectorAccountRequest.newBuilder().setMeta(newMeta()).setAccount(account).setName(name).build()).ok()
    }

    override suspend fun setConnectorAccess(request: SetConnectorAccessRequest.Builder): String =
        service.setConnectorAccess(request.setMeta(newMeta()).build()).ok().note

    override suspend fun listConnectorRequests(): List<ConnectorRequest> = service.listConnectorRequests(ListConnectorRequestsRequest.getDefaultInstance()).ok().requestsList

    override suspend fun decideConnectorRequest(id: String, decline: Boolean, forAgent: Boolean, forProject: Boolean, forEveryProject: Boolean): String =
        service.decideConnectorRequest(
            DecideConnectorRequestRequest.newBuilder().setMeta(newMeta()).setId(id).setDecline(decline).setForAgent(forAgent).setForProject(forProject).setForEveryProject(forEveryProject).build(),
        ).ok().note

    override suspend fun disallowConnector(id: String): String =
        service.disallowConnector(DisallowConnectorRequest.newBuilder().setMeta(newMeta()).setId(id).build()).ok().note

    override suspend fun listGuidance(): List<GuidanceNote> = service.getGuidance(GetGuidanceRequest.newBuilder().setList(true).build()).ok().notesList

    override suspend fun guidanceLog(scope: String): List<GuidanceVersion> = service.guidanceLog(GuidanceLogRequest.newBuilder().setScope(scope).build()).ok().versionsList

    // `unchanged` is what says no version was made: an older home never sets it, which counts as changed.
    override suspend fun setGuidance(scope: String, body: String): Boolean {
        val r = service.setGuidance(SetGuidanceRequest.newBuilder().setMeta(newMeta()).setScope(scope).setBody(body).build()).ok()
        return !r.unchanged
    }

    override suspend fun revertGuidance(scope: String, version: Long): Boolean {
        val r = service.revertGuidance(RevertGuidanceRequest.newBuilder().setMeta(newMeta()).setScope(scope).setVersion(version).build()).ok()
        return !r.unchanged
    }

    override suspend fun setSecret(name: String, kind: String, about: String, value: String) {
        service.setSecret(
            SetSecretRequest.newBuilder().setMeta(newMeta()).setName(name).setKind(kind).setAbout(about).setValue(com.google.protobuf.ByteString.copyFromUtf8(value)).build(),
        ).ok()
    }

    override suspend fun deleteSecret(name: String) {
        service.deleteSecret(DeleteSecretRequest.newBuilder().setMeta(newMeta()).setName(name).build()).ok()
    }

    override suspend fun handOverRun(runId: String, to: String, back: Boolean, decision: String): List<String> =
        service.handOverRun(HandOverRunRequest.newBuilder().setMeta(newMeta()).setRunId(runId).setTo(to).setBack(back).setDecision(decision).build()).ok().notesList

    override suspend fun resumeAgent(agent: String) {
        service.resumeAgent(ResumeAgentRequest.newBuilder().setMeta(newMeta()).setAgent(agent).setWait(true).build()).ok()
    }

    override suspend fun retireAgent(agent: String): List<String> =
        service.retireAgent(RetireAgentRequest.newBuilder().setMeta(newMeta()).setAgent(agent).build()).ok().leftUndoneList

    override suspend fun renameRun(runId: String, title: String) {
        service.renameRun(RenameRunRequest.newBuilder().setMeta(newMeta()).setRunId(runId).setTitle(title).build()).ok()
    }

    override suspend fun stopRun(runId: String): List<String> =
        service.stopRun(StopRunRequest.newBuilder().setMeta(newMeta()).setRunId(runId).build()).ok().leftUndoneList

    override suspend fun deleteRun(runId: String): List<String> =
        service.deleteRun(DeleteRunRequest.newBuilder().setMeta(newMeta()).setRunId(runId).build()).ok().worktreesList
            .filter { (it.worktree.isNotEmpty() && !it.worktreeRemoved) || (it.branch.isNotEmpty() && it.branchKept) }
            .map { "${it.worktree.ifEmpty { it.branch }}: ${it.reason.ifEmpty { t("it holds work") }}" }

    private fun Throwable.asApiException(): ApiException = when (this) {
        is ApiException -> this
        is ConnectException -> ApiException(code, message ?: code.name.lowercase(), this)
        else -> ApiException(Code.UNAVAILABLE, message ?: javaClass.simpleName, this)
    }
}

/** [PairingApi] over a connection that carries no token (`PairingService` is the one service that needs none). */
class ConnectPairingApi(connection: Connection) : PairingApi {
    private val pairingService = PairingServiceClient(
        ProtocolClient(
            ConnectOkHttpClient(connection.http),
            ProtocolClientConfig(
                host = connection.baseUrl,
                serializationStrategy = GoogleJavaLiteProtobufStrategy(),
                networkProtocol = NetworkProtocol.CONNECT,
                timeoutOracle = simpleTimeouts(unaryTimeout = 20.seconds, streamTimeout = null),
            ),
        ),
    )

    override suspend fun redeem(token: String, deviceName: String, redeemId: String): Redeemed =
        when (val r = pairingService.redeemPairing(RedeemPairingRequest.newBuilder().setToken(token).setDeviceName(deviceName).setRedeemId(redeemId).build())) {
            is ResponseMessage.Success -> r.message.let { Redeemed(it.deviceId, it.deviceName, it.deviceToken, it.hostId, it.hostName, it.certFingerprint) }
            is ResponseMessage.Failure -> throw ApiException(r.cause.code, r.cause.message ?: r.cause.code.name.lowercase(), r.cause)
        }
}
