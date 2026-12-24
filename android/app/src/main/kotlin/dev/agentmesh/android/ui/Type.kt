package dev.agentmesh.android.ui

import androidx.compose.material3.Typography
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.Font
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontVariation
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.TextUnit
import androidx.compose.ui.unit.sp
import dev.agentmesh.android.R

/**
 * The bundled fonts, the desktop app's pair (OFL 1.1, `android/licenses/`): Onest for the interface, in static weights, and
 * JetBrains Mono for code, the terminal and ids.
 */
val Onest = FontFamily(
    Font(R.font.onest_400, FontWeight(400)), Font(R.font.onest_500, FontWeight(500)), Font(R.font.onest_600, FontWeight(600)),
    Font(R.font.onest_700, FontWeight(700)), Font(R.font.onest_800, FontWeight(800)),
)
val JetBrainsMono = FontFamily(listOf(400, 500).map { w -> Font(R.font.jetbrains_mono, FontWeight(w), variationSettings = FontVariation.Settings(FontVariation.weight(w))) })

private fun style(size: Int, line: Int, weight: Int = 400, family: FontFamily = Onest, tracking: TextUnit = 0.sp) =
    TextStyle(fontFamily = family, fontSize = size.sp, lineHeight = line.sp, fontWeight = FontWeight(weight), letterSpacing = tracking)

/** The type scale of the design: a row's title 16 bold, its line 14.5, its meta 13, the chat's prose 16. Sentence case, never capitals. */
val MeshTypography = Typography(
    displayLarge = style(34, 42, 800), displayMedium = style(32, 40, 800), displaySmall = style(30, 36, 800),
    headlineLarge = style(30, 36, 800), headlineMedium = style(24, 30, 700), headlineSmall = style(20, 26, 700),
    titleLarge = style(18, 24, 700), titleMedium = style(16, 21, 700), titleSmall = style(15, 20, 600),
    bodyLarge = style(16, 24), bodyMedium = style(14, 20), bodySmall = style(13, 18),
    labelLarge = style(15, 20, 600), labelMedium = style(13, 17, 500), labelSmall = style(12, 16, 500),
)

val Mono = JetBrainsMono
val MonoSmall = TextStyle(fontFamily = JetBrainsMono, fontSize = 13.sp, lineHeight = 18.sp)
