package persona.feature.assistant

import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.remember
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.test.junit4.ComposeContentTestRule
import persona.core.designsystem.AppStyleStore
import persona.core.designsystem.LocalAppStyleStore

/** The flat drawer has a main-chat header shortcut and its first row menu belongs to an ordinary chat. */
internal fun ComposeContentTestRule.setFlatSidebarContent(content: @Composable () -> Unit) {
    setContent {
        val context = LocalContext.current
        val styles = remember(context) { AppStyleStore(context).apply { setSidebarConversationTreeEnabled(false) } }
        CompositionLocalProvider(LocalAppStyleStore provides styles, content = content)
    }
}
