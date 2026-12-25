package dev.agentmesh.android.ui

import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.Text
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.lang.t

/** A screen over a project's work: its head on [ground], and the [body] a sheet with round shoulders under it. */
@Composable
fun SheetFrame(ground: Color, modifier: Modifier = Modifier, head: @Composable ColumnScope.() -> Unit, body: @Composable () -> Unit) {
    Column(modifier.fillMaxSize().background(ground).statusBarsPadding()) {
        head()
        Box(
            Modifier.weight(1f).fillMaxWidth().clip(RoundedCornerShape(topStart = 32.dp, topEnd = 32.dp)).background(MaterialTheme.colorScheme.background).navigationBarsPadding(),
            contentAlignment = Alignment.TopCenter,
        ) { body() }
    }
}

/** The head's row: the way back (none [beside] the home screen), then what the screen is. */
@Composable
fun HeadRow(beside: Boolean, onBack: () -> Unit, content: @Composable RowScope.() -> Unit) {
    Row(Modifier.fillMaxWidth().heightIn(min = 72.dp).padding(start = if (beside) 16.dp else 4.dp, end = 4.dp, top = 4.dp, bottom = 4.dp), verticalAlignment = Alignment.CenterVertically) {
        if (!beside) IconButton(onClick = onBack, Modifier.size(48.dp).testTag("back")) { Icon(Lucide.ArrowLeft, t("Back"), Modifier.size(22.dp)) }
        content()
    }
}

/** The bar of a page of its own (settings, activity): the way back and what the page is. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun PageBar(title: String, onBack: () -> Unit, actions: @Composable RowScope.() -> Unit = {}) = TopAppBar(
    title = { Text(title, style = MaterialTheme.typography.headlineSmall) }, actions = actions,
    navigationIcon = { IconButton(onClick = onBack, Modifier.testTag("back")) { Icon(Lucide.ArrowLeft, t("Back"), Modifier.size(22.dp)) } },
    colors = TopAppBarDefaults.topAppBarColors(containerColor = MaterialTheme.colorScheme.background, scrolledContainerColor = MaterialTheme.colorScheme.background),
)
