package dev.agentmesh.android

import dev.agentmesh.android.derive.Vendor
import dev.agentmesh.android.derive.currentModel
import dev.agentmesh.android.derive.modelChoices
import dev.agentmesh.android.derive.modelLabel
import dev.agentmesh.android.derive.providersOf
import dev.agentmesh.gen.agentmesh.v1.Setting
import com.google.protobuf.ListValue
import com.google.protobuf.Value
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

class ModelLabelTest {
    /** The cases the desktop's `modelLabel` is held to as well (`shared/model-label/cases.json`). */
    @Test fun `every shared case gives the same label as on the desktop`() {
        val cases = Json.parseToJsonElement(File("../../shared/model-label/cases.json").readText()).jsonObject["cases"]!!.jsonArray
        assertTrue(cases.size >= 10)
        for (c in cases) {
            val o = c.jsonObject
            assertEquals(o["model"]!!.jsonPrimitive.content, o["label"]!!.jsonPrimitive.content, modelLabel(o["model"]!!.jsonPrimitive.content))
        }
    }

    private fun chain(key: String, vararg models: String): Pair<String, Setting> {
        val list = ListValue.newBuilder().apply { models.forEach { addValues(Value.newBuilder().setStringValue(it)) } }
        return key to Setting.newBuilder().setKey(key).setValue(Value.newBuilder().setListValue(list)).build()
    }

    @Test fun `the choices are the tiers' chains and the host's list, once each, for one CLI`() {
        val settings = mapOf(
            chain("tiers.claude.light.model", "haiku"), chain("tiers.claude.mid.model", "sonnet", "Haiku"),
            chain("tiers.claude.strong.model", "opus"), chain("tiers.agy.mid.model", "hydrogen"),
        )
        assertEquals(listOf("haiku", "sonnet", "opus"), modelChoices(settings, "claude", emptyList()))
        assertEquals(listOf("hydrogen", "neon"), modelChoices(settings, "agy", listOf("Hydrogen", "neon")))
    }

    @Test fun `the listed model an agent runs on is the longest name its model contains`() {
        assertEquals("opus", currentModel("claude-opus-5-5", listOf("opus", "sonnet")))
        assertEquals("gpt-5-codex", currentModel("openai/gpt-5-codex", listOf("gpt-5", "gpt-5-codex")))
        assertEquals(null, currentModel("", listOf("opus")))
        assertEquals(null, currentModel("kimi-k2", listOf("opus")))
    }

    @Test fun `the providers start with the agent's own`() {
        assertEquals(listOf(Vendor.Claude, Vendor.DeepSeek), providersOf("opencode", "claude-opus-5-5", listOf("deepseek-v4-flash", "opus")))
        assertEquals(listOf(Vendor.Gemini), providersOf("agy", "", listOf("hydrogen", "neon")))
        assertEquals(listOf(Vendor.Claude), providersOf("claude", "", emptyList()))
    }
}
