package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.lang.t

/** The connection's own log (what it did and why), newest last: where to look when a host won't connect. */
@Composable
fun LogScreen(runtime: HostRuntime, onBack: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    Scaffold(topBar = {
        PageBar(t("Connection log"), onBack)
    }) { pad ->
        if (state.log.isEmpty()) {
            Text(t("Nothing yet."), Modifier.padding(pad).padding(16.dp))
        } else {
            LazyColumn(Modifier.padding(pad).fillMaxSize(), reverseLayout = true) {
                items(state.log.asReversed()) {
                    Text("${clock(it.atMs)}  ${it.text}", Modifier.padding(horizontal = 20.dp, vertical = 4.dp), style = MonoSmall)
                }
            }
        }
    }
}
