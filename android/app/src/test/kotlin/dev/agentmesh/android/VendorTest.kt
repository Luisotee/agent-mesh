package dev.agentmesh.android

import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import dev.agentmesh.android.derive.Vendor
import dev.agentmesh.android.derive.modelVendor
import dev.agentmesh.android.derive.vendorOf
import dev.agentmesh.android.derive.modelVendor
import dev.agentmesh.android.derive.vendorOfKind
import dev.agentmesh.android.derive.modelVendor
import dev.agentmesh.android.derive.vendorOfModel
import dev.agentmesh.android.theme.Themes
import dev.agentmesh.android.ui.AgentMeshTheme
import dev.agentmesh.android.ui.VENDOR_MARKS
import dev.agentmesh.android.ui.VendorIcon
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File

/** The desktop's `vendor.test.ts`, case for case, and a check that the marks are the desktop's own strings. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36])
class VendorTest {
    @get:Rule val compose = createComposeRule()

    @Test fun `a CLI is known by its kind`() {
        assertEquals(
            listOf(Vendor.Claude, Vendor.Gemini, Vendor.OpenCode, Vendor.Copilot, Vendor.OpenAI, Vendor.Claude, Vendor.Other),
            listOf("claude", "agy", "opencode", "copilot", "codex", "Claude ", "mystery").map(::vendorOfKind),
        )
    }

    @Test fun `a model is known by its name or family`() {
        val cases = mapOf(
            "claude-sonnet-5-5" to Vendor.Claude, "opus" to Vendor.Claude, "haiku" to Vendor.Claude, "anthropic/claude-opus-5-5" to Vendor.Claude,
            "gemini-4-neon-high" to Vendor.Gemini, "neon" to Vendor.Gemini, "gemini-3-pro" to Vendor.Gemini, "hydrogen" to Vendor.Gemini, "carbon" to Vendor.Gemini, "argon" to Vendor.Gemini,
            "gpt-5" to Vendor.OpenAI, "gpt-5-pro" to Vendor.OpenAI, "o3-pro" to Vendor.OpenAI, "openai/gpt-5-pro" to Vendor.OpenAI, "o3-mini" to Vendor.OpenAI, "openai/gpt-5" to Vendor.OpenAI, "codex" to Vendor.OpenAI, "gpt-oss-120b-medium" to Vendor.OpenAI,
            "deepseek-v4" to Vendor.DeepSeek, "deepseek-v4-flash" to Vendor.DeepSeek, "deepseek-v4-pro" to Vendor.DeepSeek, "" to Vendor.Other, "llama-4" to Vendor.Other,
            // An effort word (`flash`, `pro`) is not a vendor: these were Gemini marks before.
            "flash" to Vendor.Other, "pro" to Vendor.Other,
            // Every provider `opencode models` lists under `opencode/` and `opencode-go/`, plus agy's own.
            "opencode/beam-free" to Vendor.Other, "opencode/big-pickle" to Vendor.Other, "opencode/deepseek-v4.1-flash-free" to Vendor.DeepSeek,
            "opencode/flint-40b-free" to Vendor.Other, "opencode/hy4-flash-free" to Vendor.Tencent, "opencode/iceman-free" to Vendor.Other,
            "opencode/mimo-v2.6-flash-free" to Vendor.Xiaomi, "opencode/nemotron-3.5-lightning-free" to Vendor.Nvidia, "opencode/nemotron-3.5-super-vl-free" to Vendor.Nvidia,
            "opencode/seaglass-alpha-free" to Vendor.Other, "opencode/tidepool-alpha-free" to Vendor.Other,
            "opencode-go/beam-free" to Vendor.Other, "opencode-go/claude-haiku-5-5" to Vendor.Claude, "opencode-go/deepseek-v4-pro" to Vendor.DeepSeek,
            "opencode-go/deepseek-v4.1-flash" to Vendor.DeepSeek, "opencode-go/gemini-4-argon" to Vendor.Gemini, "opencode-go/glm-5.3" to Vendor.Zai,
            "opencode-go/glm-5.3-flash" to Vendor.Zai, "opencode-go/gpt-5.6-luna" to Vendor.OpenAI, "opencode-go/gpt-6-luna" to Vendor.OpenAI,
            "opencode-go/grok-4.7" to Vendor.Xai, "opencode-go/hungerg-free" to Vendor.Other, "opencode-go/hy3" to Vendor.Tencent, "opencode-go/hy4" to Vendor.Tencent,
            "opencode-go/hy4-flash-free" to Vendor.Tencent, "opencode-go/hy4-preview" to Vendor.Tencent, "opencode-go/iceman-contributor-free" to Vendor.Other,
            "opencode-go/kimi-k2.7-code" to Vendor.Moonshot, "opencode-go/kimi-k3" to Vendor.Moonshot, "opencode-go/kimi-k3.1-pro" to Vendor.Moonshot,
            "opencode-go/longcat-2.5" to Vendor.Meituan, "opencode-go/mimo-v2.6-flash" to Vendor.Xiaomi, "opencode-go/mimo-v2.6-pro" to Vendor.Xiaomi,
            "opencode-go/minimax-m3" to Vendor.MiniMax, "opencode-go/minimax-m3.1-flash" to Vendor.MiniMax,
            "opencode-go/muse-spark-1.2-contributor" to Vendor.Other, "opencode-go/muse-spark-1.3-contributor" to Vendor.Other,
            "opencode-go/qwen3.7-plus" to Vendor.Qwen, "opencode-go/qwen3.8-flash" to Vendor.Qwen, "opencode-go/qwen3.8-max" to Vendor.Qwen, "opencode-go/qwen4-max" to Vendor.Qwen,
            "opencode-go/step-5-preview" to Vendor.Stepfun,
        )
        for ((m, v) in cases) assertEquals(m, v, vendorOfModel(m))
    }

    @Test fun `an agent is drawn in the plan its usage is billed to, whichever model runs on it`() {
        // The CLI's plan, today.
        assertEquals(Vendor.OpenCode, vendorOf("opencode", "deepseek-v4"))
        assertEquals(Vendor.OpenCode, vendorOf("opencode", "kimi-k3.1-pro"))
        assertEquals(Vendor.OpenCode, vendorOf("opencode", ""))
        assertEquals(Vendor.Copilot, vendorOf("copilot", "claude-sonnet-5-5"))
        assertEquals(Vendor.Gemini, vendorOf("agy", "claude-opus-5-5-low"))
        assertEquals(Vendor.Gemini, vendorOf("agy", "gpt-oss-120b-medium"))
        assertEquals(Vendor.OpenAI, vendorOf("codex", "gemini-4"))
        assertEquals(Vendor.Claude, vendorOf("claude", "sonnet"))
        assertEquals(Vendor.Claude, vendorOf("claude", "claude-opus-5-5"))
        assertEquals(Vendor.Claude, vendorOf("claude", ""))
        // The Claude-via-Go hook: a Claude agent on another provider's known model bills OpenCode.
        assertEquals(Vendor.OpenCode, vendorOf("claude", "gpt-5"))
        assertEquals(Vendor.OpenCode, vendorOf("claude", "glm-5.3"))
        assertEquals(Vendor.OpenCode, vendorOf("claude", "kimi-k3.1-pro"))
        // A model id the app does not know could still be a Claude one: keep the CLI's plan.
        assertEquals(Vendor.Claude, vendorOf("claude", "mystery"))
        assertEquals(Vendor.Other, vendorOf("unknown-cli", "gemini-4"))
        assertEquals(Vendor.Other, vendorOf("unknown-cli", ""))
    }

    @Test fun `a model shown on its own takes its provider's mark, falling back to the CLI's`() {
        assertEquals(Vendor.DeepSeek, modelVendor("opencode", "deepseek-v4"))
        assertEquals(Vendor.Claude, modelVendor("copilot", "claude-sonnet-5-5"))
        assertEquals(Vendor.OpenCode, modelVendor("opencode", ""))
        assertEquals(Vendor.OpenAI, modelVendor("claude", "gpt-5"))
        assertEquals(Vendor.Zai, modelVendor("claude", "glm-5.3"))
        assertEquals(Vendor.Moonshot, modelVendor("claude", "kimi-k3.1-pro"))
        assertEquals(Vendor.Claude, modelVendor("agy", "sonnet"))
        assertEquals(Vendor.Gemini, modelVendor("codex", "gemini-4"))
        assertEquals(Vendor.Other, modelVendor("unknown-cli", "mystery"))
    }

    /** The marks are the desktop's strings, so an icon is the same on both apps; a new or changed mark there fails here until `VendorMarks.kt` follows. */
    @Test fun `the marks are the desktop's`() {
        val ts = File("../../desktop/src/vendor-marks.ts").readText()
        val theirs = Regex("""(?m)^\s*(\w+): '([^']+)',?$""").findAll(ts).associate { it.groupValues[1] to it.groupValues[2] }
        assertEquals(theirs, VENDOR_MARKS)
    }

    @Test fun `an icon names its vendor, a mark for most and a letter for the rest`() {
        val theme = Themes.resolve(Themes.parse(File("../../shared/themes/dracula.json").readText()))
        compose.setContent {
            AgentMeshTheme(theme) {
                androidx.compose.foundation.layout.Column {
                    VendorIcon("claude")
                    VendorIcon("codex")
                    // An OpenCode agent on a Kimi model bills OpenCode, so it gets the OpenCode mark.
                    VendorIcon("opencode", "kimi-k3.1-pro")
                    VendorIcon("mystery")
                }
            }
        }
        compose.onNodeWithContentDescription("Anthropic Claude").assertIsDisplayed()
        compose.onNodeWithContentDescription("OpenAI").assertIsDisplayed()
        compose.onNodeWithContentDescription("OpenCode").assertIsDisplayed()
        compose.onNodeWithContentDescription("mystery").assertIsDisplayed()
    }
}
