package dev.agentmesh.android.net

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody

/** The most of a reply one report carries (the collector's own cap, daemon/packaging/ratings-collector). */
const val REPORT_MAX_CHARS = 4000

private const val REPORT_URL = "https://ratings.agent-mesh.luisotee.com/v1/report"

private val client = OkHttpClient.Builder().followRedirects(false).followSslRedirects(false).build()

/** Sends a reply the user reports as offensive to the maintainers: [text] and nothing else. False when it did not arrive. */
suspend fun sendReplyReport(text: String): Boolean = withContext(Dispatchers.IO) {
    val body = buildJsonObject { put("text", JsonPrimitive(text)) }.toString().toRequestBody("application/json".toMediaType())
    runCatching { client.newCall(Request.Builder().url(REPORT_URL).post(body).build()).execute().use { it.isSuccessful } }.getOrDefault(false)
}
