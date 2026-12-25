package dev.agentmesh.android.ui

import dev.agentmesh.android.lang.tr
import androidx.compose.foundation.border
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.graphics.withSave
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.derive.Vendor
import dev.agentmesh.android.derive.modelVendor
import dev.agentmesh.android.theme.VendorColors

/** Each vendor's colour in the theme in use; an unknown vendor is quiet. */
fun vendorColor(v: Vendor, c: VendorColors, quiet: Color): Color = when (v) {
    Vendor.Claude -> c.claude
    Vendor.Gemini -> c.gemini
    Vendor.OpenAI -> c.openai
    Vendor.Copilot -> c.copilot
    Vendor.Cursor -> c.cursor
    Vendor.OpenCode -> c.opencode
    Vendor.DeepSeek -> c.deepseek
    Vendor.Moonshot -> c.moonshot
    Vendor.Zai -> c.zai
    Vendor.Qwen -> c.qwen
    Vendor.MiniMax -> c.minimax
    Vendor.Xiaomi -> c.xiaomi
    // The monochrome brands wear the theme's text colour.
    Vendor.Xai, Vendor.Mistral, Vendor.Reflection -> c.xai
    Vendor.Tencent -> c.tencent
    Vendor.Meituan -> c.meituan
    Vendor.Nvidia -> c.nvidia
    Vendor.Stepfun -> c.stepfun
    Vendor.Local -> c.local
    Vendor.Other -> quiet
}

private val MARK_KEY = mapOf(
    Vendor.Claude to "claude", Vendor.Gemini to "gemini", Vendor.Copilot to "copilot", Vendor.OpenCode to "opencode",
    Vendor.DeepSeek to "deepseek", Vendor.Moonshot to "moonshot", Vendor.Zai to "zai", Vendor.Qwen to "qwen",
    Vendor.MiniMax to "minimax", Vendor.Xiaomi to "xiaomi", Vendor.Xai to "xai", Vendor.Tencent to "tencent",
    Vendor.Meituan to "meituan", Vendor.Nvidia to "nvidia", Vendor.Stepfun to "stepfun", Vendor.Mistral to "mistral",
    Vendor.Reflection to "reflection", Vendor.Cursor to "xai", Vendor.OpenAI to "codex", // Grok Build is xAI's
    Vendor.Local to "local",
)

/** The flask of the desktop's lucide `flask-conical` (24x24, stroked), parsed once: material-icons-core has no science/flask icon. */
private val FLASK_PATH: Path by lazy {
    PathParser().parsePathString(
        "M14 2v6a2 2 0 0 0 .245.96l5.51 10.08A2 2 0 0 1 18 22H6a2 2 0 0 1-1.755-2.96l5.51-10.08A2 2 0 0 0 10 8V2 " +
            "M6.453 15h11.094 M8.5 2h7",
    ).toPath()
}

/**
 * The small flask marking an agent running in a Claude A/B experiment (`atis`): drawn where the desktop draws lucide's
 * `FlaskConical` — on an agent's card and on the composer's model chip, only when the agent has a value. The full
 * `atis <value>` text stays in the details view; [contentDescription] carries it for a screen reader (the desktop's tooltip words).
 */
@Composable
fun ExperimentIcon(contentDescription: String, size: Dp = 14.dp, modifier: Modifier = Modifier) {
    val needs = stateColors.needs
    Canvas(modifier.size(size).semantics { this.contentDescription = contentDescription }) {
        val k = this.size.minDimension / 24f
        drawContext.canvas.withSave {
            drawContext.canvas.scale(k, k)
            drawPath(FLASK_PATH, needs, style = Stroke(width = 2f, cap = StrokeCap.Round, join = StrokeJoin.Round))
        }
    }
}

/** The marks' paths, parsed once: they are 24x24 and stay in that box until drawn. */
private val PATHS: Map<String, Path> by lazy { VENDOR_MARKS.mapValues { (_, d) -> PathParser().parsePathString(d).toPath() } }

/**
 * The mark of the vendor whose [model] it is, in the vendor's brand colour: of a model whose maker is unknown or has no mark, its
 * CLI's ([kind]); or the [vendor] given. Codex shows a terminal of ours; an unknown kind gets a letter badge, so a row never
 * lacks its icon.
 */
@Composable
fun VendorIcon(kind: String = "", model: String = "", vendor: Vendor? = null, size: Dp = 16.dp, modifier: Modifier = Modifier) {
    val v = vendor ?: modelVendor(kind, model)
    val color = vendorColor(v, LocalMeshTheme.current.vendors, MaterialTheme.colorScheme.onSurfaceVariant)
    val label = if (v == Vendor.Other && kind.isNotEmpty()) kind else tr(v.label)
    val path = MARK_KEY[v]?.let { PATHS[it] }
    if (path != null) {
        Canvas(modifier.size(size).semantics { contentDescription = label }) {
            val k = this.size.minDimension / 24f
            drawContext.canvas.withSave {
                drawContext.canvas.scale(k, k)
                drawPath(path, color)
            }
        }
    } else {
        val letter = kind.trim().take(1).uppercase().ifEmpty { "?" }
        Box(
            modifier.size(size).border(1.dp, color, RoundedCornerShape(size / 5)).clearAndSetSemantics { contentDescription = label },
            contentAlignment = Alignment.Center,
        ) {
            // The glyph is sized from the box in dp, so a large system font scale doesn't outgrow the badge.
            val glyph = with(LocalDensity.current) { (size * 0.6f).toSp() }
            Text(letter, color = color, fontSize = glyph, lineHeight = glyph, fontWeight = FontWeight.SemiBold)
        }
    }
}
