package dev.agentmesh.android.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalWindowInfo
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp

/** Material's width classes (compact below 600 dp, medium to 840 dp, expanded from it), read from the window, not the screen. */
enum class WidthClass { Compact, Medium, Expanded }

/**
 * What the window's size changes about the layout: the drawer (the project list) stays open beside the chat from the
 * medium class on, as long as the window is tall enough for it (a phone in landscape is only about 360 to 410 dp tall,
 * so it keeps the sliding drawer), and an expanded one gives it a little more room.
 */
data class WindowLayout(val width: WidthClass, val landscape: Boolean, val listBeside: Boolean, val drawerWidth: Dp)

/** The breakpoints in one place, pure so the rules are readable (the Compose-less [windowLayoutOf]). */
fun windowLayoutOf(widthDp: Float, heightDp: Float): WindowLayout {
    val width = when {
        widthDp >= 840f -> WidthClass.Expanded
        widthDp >= 600f -> WidthClass.Medium
        else -> WidthClass.Compact
    }
    // A phone in landscape can be expanded wide (900 dp) and still only 400 dp tall: the height decides for every class but compact.
    val beside = width != WidthClass.Compact && heightDp >= 480f
    return WindowLayout(width, landscape = widthDp > heightDp, listBeside = beside, drawerWidth = if (width == WidthClass.Expanded) 320.dp else 280.dp)
}

@Composable
fun rememberWindowLayout(): WindowLayout {
    val size = LocalWindowInfo.current.containerSize
    val density = LocalDensity.current
    return remember(size, density) { windowLayoutOf(size.width / density.density, size.height / density.density) }
}

/** The widest a chat or a list reads well: beyond it the column is centred, not stretched across a tablet. */
val ReadingWidth = 860.dp

/** Details stays a bottom sheet below this width of what is left beside the drawer, and is a panel beside the chat from it. */
val SidePanelMinWidth = 800.dp
val SidePanelWidth = 360.dp
