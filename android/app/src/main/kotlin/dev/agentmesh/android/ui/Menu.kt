package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.unit.dp

/** Every menu of the app: a step above the page it opens over, which has the ground a stock menu would take. */
@Composable
fun Menu(open: Boolean, onDismiss: () -> Unit, content: @Composable ColumnScope.() -> Unit) {
    val r = rail
    DropdownMenu(open, onDismiss, shape = RoundedCornerShape(20.dp), containerColor = r.agent.compositeOver(r.field), content = content)
}

/** What the entries under it choose, in a menu that offers more than one choice. */
@Composable
fun MenuTitle(text: String) = Text(text, Modifier.padding(horizontal = 12.dp, vertical = 8.dp), style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
