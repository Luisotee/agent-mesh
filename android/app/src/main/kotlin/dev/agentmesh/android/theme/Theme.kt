package dev.agentmesh.android.theme

import androidx.compose.material3.ColorScheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.graphics.luminance
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.store.HostState
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json

/**
 * A theme is one JSON file of semantic tokens (docs/apps.md, "Settings, search and keyboard"): surfaces, text,
 * accent, the five agent states, and the terminal's colours. The files are in `assets/themes/` and use the
 * desktop's token names, so a theme is data and a new one is a new file. A token a file leaves out is derived from
 * the others ([resolve]).
 */
@Serializable
data class ThemeSpec(
    val name: String,
    val dark: Boolean,
    val tokens: Map<String, String>,
    /** background, foreground, cursor, selection, the eight colours and their `bright` ones (`brightRed`…); what is left out is derived. */
    val terminal: Map<String, String> = emptyMap(),
    /** The desktop's fonts and density (the files are shared); Android keeps its own type and spacing. */
    val font: ThemeFont = ThemeFont(),
    val density: String = "compact",
)

@Serializable
data class ThemeFont(val sans: String = "Onest" /* lang:ok: a font name */, val mono: String = "JetBrains Mono" /* lang:ok: a font name */)

/** The agent states' colours, which Material's scheme has no place for. */
data class StateColors(
    val working: Color, val needs: Color, val idle: Color, val done: Color, val failed: Color, val unknown: Color,
)

/** The terminal's screen and its 16 ANSI colours (index 0..15). */
data class TerminalColors(val background: Color, val foreground: Color, val cursor: Color, val selection: Color, val ansi: List<Color>)

/** Each vendor's brand colour in this theme (`vendor-*`: the monochrome brands use the theme's text colour). */
data class VendorColors(
    val claude: Color, val gemini: Color, val openai: Color, val copilot: Color, val cursor: Color, val opencode: Color, val deepseek: Color,
    val moonshot: Color, val zai: Color, val qwen: Color, val minimax: Color, val xiaomi: Color, val xai: Color,
    val tencent: Color, val meituan: Color, val nvidia: Color, val stepfun: Color, val local: Color,
)

/** A project's colour, and the [tint] its page and its chat's header take. */
data class Tone(val color: Color, val tint: Color)

/** The parts of the Rail look Material's scheme has no place for (the desktop's `Rail`, `app/crates/app/src/theme.rs`). */
data class RailColors(
    /** Text and icons on a project's colour. */
    val ink: Color,
    /** The page of the Leads tab, and a card on the background. */
    val page: Color,
    /** The composer and the cards that ask. */
    val field: Color, val fieldLine: Color,
    /** The number and the badge of what waits for the user, what is written on it, and the same said in text. */
    val need: Color, val onNeed: Color, val needText: Color,
    /** The disc of a worker, a quiet button's surface, and a ring's track. */
    val agent: Color, val soft: Color, val track: Color,
    /** The row that is open or picked, over a tint. */
    val sunk: Color,
    /** What is drawn straight on the background: the crown, a working ring, the new-for-you dot. */
    val drawn: Color,
)

/** How many identity hues a theme has (`hue-1`…`hue-8`): a project's colour is one of them (`derive/Hue.kt`). */
const val HUES = 8

/**
 * A resolved theme: Material's scheme, the agent states' colours, the terminal's, and what the desktop's look added
 * (the identity [hues] a project is drawn in, the [vendors]' brand colours, the needs-you [glow]).
 */
class MeshTheme(
    val name: String, val dark: Boolean, val scheme: ColorScheme, val states: StateColors, val terminal: TerminalColors,
    val hues: List<Color>, val vendors: VendorColors, val glow: Color,
    /** The colours a project can take, in the order of [dev.agentmesh.android.derive.COLOUR_NAMES]. */
    val tones: List<Tone>, val rail: RailColors,
)

object Themes {
    /** The design's own look: what the app wears until a host or this device names a theme. */
    const val DEFAULT = "Rail" /* lang:ok: a theme name */
    /** The theme of a phone that follows the system's mode, in its light one. */
    const val LIGHT = "Alucard" /* lang:ok: a theme name */
    private val json = Json { ignoreUnknownKeys = true }

    /** The Rail look (`app/crates/app/src/theme.rs`, `Rail::dark` and `TONES`), in the tokens of a theme file. */
    val Rail = ThemeSpec(
        DEFAULT, dark = true,
        tokens = mapOf(
            "background" to "#19181d", "foreground" to "#fbf9ff", "surface" to "#131217", "card" to "#2b2933", "popover" to "#2c2a33",
            "muted" to "#3a3744", "muted-foreground" to "#c0bccb", "border" to "#3a3841", "input" to "#4b4855",
            "primary" to "#fbf9ff", "primary-foreground" to "#17141c", "secondary" to "#33303b", "secondary-foreground" to "#fbf9ff",
            "accent" to "#3e3a49", "accent-foreground" to "#fbf9ff", "destructive" to "#ff9d9d", "destructive-foreground" to "#17141c",
            "state-working" to "#6fd3ff", "state-needs" to "#ffd76e", "state-idle" to "#aaa5b8", "state-done" to "#d7ff6b", "state-failed" to "#ff9d9d", "state-unknown" to "#aaa5b8",
            "ink" to "#17141c", "page" to "#2b2933", "field" to "#2c2a33", "on-need" to "#17141c", "need-text" to "#ffd76e", "glow" to "#ffd76e",
            "tone-violet" to "#b99bff", "tint-violet" to "#2e2650", "tone-pink" to "#ff86c3", "tint-pink" to "#44203a", "tone-sky" to "#6fd3ff", "tint-sky" to "#15394d",
            "tone-teal" to "#54dcc4", "tint-teal" to "#113d3a", "tone-lime" to "#b9d96a", "tint-lime" to "#323d1a", "tone-indigo" to "#8fa8ff", "tint-indigo" to "#252e61",
            "hue-1" to "#ff86c3", "hue-2" to "#b99bff", "hue-3" to "#6fd3ff", "hue-4" to "#54dcc4", "hue-5" to "#b9d96a", "hue-6" to "#8fa8ff", "hue-7" to "#ff9d9d", "hue-8" to "#ffd76e",
            "vendor-claude" to "#d97757", "vendor-gemini" to "#a78bfa", "vendor-deepseek" to "#6b84ff", "vendor-qwen" to "#9381f3", "vendor-minimax" to "#ec5f83", "vendor-xiaomi" to "#ff6900",
            "vendor-tencent" to "#478dff", "vendor-meituan" to "#ffd100", "vendor-nvidia" to "#75b800", "vendor-stepfun" to "#8988ed", "vendor-local" to "#6fd3ff",
        ),
        terminal = mapOf(
            "background" to "#131217", "foreground" to "#e6e2ee", "cursor" to "#fbf9ff", "selection" to "#3e3a49", "black" to "#131217", "red" to "#ff9d9d", "green" to "#b9d96a",
            "yellow" to "#ffd76e", "blue" to "#8fa8ff", "magenta" to "#ff86c3", "cyan" to "#54dcc4", "white" to "#e6e2ee",
        ),
    )

    fun parse(text: String): ThemeSpec = json.decodeFromString(ThemeSpec.serializer(), text)

    fun color(hex: String): Color {
        val h = hex.trim().removePrefix("#")
        require(h.length == 6 || h.length == 8) { "not a colour: $hex" /* lang:ok: an internal error */ }
        val v = h.toLong(16)
        return if (h.length == 6) Color(0xFF000000 or v) else Color(v)
    }

    private fun lighten(c: Color, by: Float) = Color(c.red + (1 - c.red) * by, c.green + (1 - c.green) * by, c.blue + (1 - c.blue) * by, c.alpha)

    fun resolve(spec: ThemeSpec): MeshTheme {
        val t = spec.tokens
        fun tok(key: String, vararg fallbacks: String): Color {
            for (k in listOf(key) + fallbacks) t[k]?.let { return color(it) }
            error("theme ${spec.name} has no token $key" /* lang:ok: an internal error */)
        }
        val background = tok("background")
        val foreground = tok("foreground")
        val surface = tok("surface", "background")
        val card = tok("card", "surface", "background")
        val popover = tok("popover", "card", "surface", "background")
        val muted = tok("muted", "card", "surface", "background")
        val mutedFg = tok("muted-foreground", "foreground")
        val border = tok("border", "muted", "card", "surface", "background")
        val primary = tok("primary")
        val onPrimary = tok("primary-foreground", "background")
        val secondary = tok("secondary", "muted", "card", "surface", "background")
        val onSecondary = tok("secondary-foreground", "foreground")
        val accent = tok("accent", "secondary", "muted", "card", "surface", "background")
        val onAccent = tok("accent-foreground", "foreground")
        val error = tok("destructive", "state-failed", "primary")
        val onError = tok("destructive-foreground", "background")
        val scheme = if (spec.dark) {
            darkColorScheme(
                primary = primary, onPrimary = onPrimary, primaryContainer = accent, onPrimaryContainer = onAccent,
                secondary = secondary, onSecondary = onSecondary, secondaryContainer = secondary, onSecondaryContainer = onSecondary,
                tertiary = primary, onTertiary = onPrimary, tertiaryContainer = accent, onTertiaryContainer = onAccent,
                background = background, onBackground = foreground, surface = background, onSurface = foreground,
                surfaceVariant = muted, onSurfaceVariant = mutedFg, inverseSurface = foreground, inverseOnSurface = background,
                error = error, onError = onError, errorContainer = error, onErrorContainer = onError,
                outline = border, outlineVariant = border,
                surfaceBright = popover, surfaceDim = surface, surfaceContainerLowest = surface, surfaceContainerLow = card,
                surfaceContainer = card, surfaceContainerHigh = popover, surfaceContainerHighest = muted,
            )
        } else {
            lightColorScheme(
                primary = primary, onPrimary = onPrimary, primaryContainer = accent, onPrimaryContainer = onAccent,
                secondary = secondary, onSecondary = onSecondary, secondaryContainer = secondary, onSecondaryContainer = onSecondary,
                tertiary = primary, onTertiary = onPrimary, tertiaryContainer = accent, onTertiaryContainer = onAccent,
                background = background, onBackground = foreground, surface = background, onSurface = foreground,
                surfaceVariant = muted, onSurfaceVariant = mutedFg, inverseSurface = foreground, inverseOnSurface = background,
                error = error, onError = onError, errorContainer = error, onErrorContainer = onError,
                outline = border, outlineVariant = border,
                surfaceBright = popover, surfaceDim = surface, surfaceContainerLowest = surface, surfaceContainerLow = card,
                surfaceContainer = card, surfaceContainerHigh = popover, surfaceContainerHighest = muted,
            )
        }
        val states = StateColors(
            working = tok("state-working", "primary"), needs = tok("state-needs", "primary"), idle = tok("state-idle", "muted-foreground", "foreground"),
            done = tok("state-done", "primary"), failed = tok("state-failed", "destructive", "primary"), unknown = tok("state-unknown", "muted-foreground", "foreground"),
        )
        val term = spec.terminal
        fun tc(key: String, fallback: Color) = term[key]?.let(::color) ?: fallback
        val red = tc("red", states.failed)
        val green = tc("green", states.done)
        val yellow = tc("yellow", states.unknown)
        val blue = tc("blue", primary)
        val magenta = tc("magenta", primary)
        val cyan = tc("cyan", states.working)
        val tBg = tc("background", surface)
        val tFg = tc("foreground", foreground)
        val normal = listOf(tc("black", tBg), red, green, yellow, blue, magenta, cyan, tc("white", tFg))
        // A theme's own bright colours when it lists them (the desktop reads the same keys), else the normal one lightened.
        val names = listOf("Black" /* lang:ok: part of a token key */, "Red" /* lang:ok: part of a token key */, "Green" /* lang:ok: part of a token key */, "Yellow" /* lang:ok: part of a token key */, "Blue" /* lang:ok: part of a token key */, "Magenta" /* lang:ok: part of a token key */, "Cyan" /* lang:ok: part of a token key */, "White" /* lang:ok: part of a token key */)
        val bright = names.mapIndexed { i, n -> tc("bright$n" /* lang:ok: a token key */, if (i == 0) states.idle else lighten(normal[i], 0.2f)) }
        val terminal = TerminalColors(tBg, tFg, tc("cursor", tFg), tc("selection", border), normal + bright)
        val hues = List(HUES) { tok("hue-${it + 1}", "primary") }
        val vendors = VendorColors(
            tok("vendor-claude", "primary"), tok("vendor-gemini", "primary"), tok("vendor-openai", "foreground"),
            tok("vendor-copilot", "foreground"), tok("vendor-cursor", "foreground"), tok("vendor-opencode", "foreground"), tok("vendor-deepseek", "primary"),
            tok("vendor-moonshot", "foreground"), tok("vendor-zai", "foreground"), tok("vendor-qwen", "primary"),
            tok("vendor-minimax", "primary"), tok("vendor-xiaomi", "primary"), tok("vendor-xai", "foreground"),
            tok("vendor-tencent", "primary"), tok("vendor-meituan", "primary"), tok("vendor-nvidia", "primary"),
            tok("vendor-stepfun", "primary"), tok("vendor-local", "primary"),
        )
        // As the desktop maps a shared theme on the Rail look (`Shared::rail`); the look's own values are its tokens below.
        val rail = RailColors(
            ink = tok("ink", "primary-foreground", "background"), page = tok("page", "card", "surface", "background"),
            field = tok("field", "card", "surface", "background"), fieldLine = tok("input", "border", "muted", "card", "surface", "background"),
            need = states.needs, onNeed = tok("on-need", "background"), needText = tok("need-text", "state-needs", "primary"),
            agent = foreground.copy(alpha = 0.15f), soft = foreground.copy(alpha = 0.12f), track = foreground.copy(alpha = 0.17f),
            sunk = if (spec.dark) color("#80141018") else foreground.copy(alpha = 0.10f), drawn = foreground,
        )
        // A tint is a colour at 14 % over the background, opaque: what is drawn on it must not see through.
        val tones = dev.agentmesh.android.derive.COLOUR_NAMES.mapIndexed { i, name ->
            val c = t["tone-$name"]?.let(::color) ?: hues[i]
            Tone(c, t["tint-$name"]?.let(::color) ?: c.copy(alpha = 0.14f).compositeOver(background))
        }
        return MeshTheme(spec.name, spec.dark, scheme, states, terminal, hues, vendors, tok("glow", "state-needs", "primary"), tones, rail)
    }

    /** Whether a theme is dark, judged by its background, for a file that doesn't say. */
    fun isDark(background: Color) = background.luminance() < 0.5f
}

/**
 * The theme a host names with its `app.theme` setting, when it has set one itself: a setting's value is the effective
 * one, so a host that never set it reports its default, which is not a choice to follow.
 */
fun hostTheme(s: HostState): String? =
    s.settings["app.theme"]?.takeIf { it.isSet }?.value?.toJson()?.let { it as? JsonPrimitive }?.takeIf { it.isString }?.content?.takeIf { it.isNotBlank() }

/** The theme the phone follows with several hosts: the first host, in the list's order, that has set one. */
fun followedTheme(states: List<HostState>): String? = states.firstNotNullOfOrNull { hostTheme(it) }
