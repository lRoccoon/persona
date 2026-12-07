package persona.core.designsystem

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.material3.Text
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class GlassScrollTest {
    @get:Rule val rule = createComposeRule()

    @Test fun aListScrollPausesTheLightAndDowngradesItsChromeUntilItSettles() {
        lateinit var list: LazyListState
        lateinit var scope: CoroutineScope
        val finish = CompletableDeferred<Unit>()
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                val listState = rememberLazyListState()
                val scrollScope = rememberCoroutineScope()
                SideEffect { list = listState; scope = scrollScope }
                JListPage("Items", state = listState, bottomBar = {
                    Row {
                        Box(Modifier.size(64.dp, 40.dp).floatingSurface(PersonaTheme.shapes.controlShape)) {
                            Text(glassChromeLevel.name)
                        }
                        Box(Modifier.size(40.dp).homeNavigationGlassSurface(interactive = false))
                    }
                }) {
                    items(50) { Text("Item $it", Modifier.height(40.dp)) }
                }
            }
        }
        rule.onNodeWithText("Liquid").assertExists()

        rule.runOnIdle {
            scope.launch {
                list.scroll {
                    scrollBy(100f)
                    finish.await()
                }
            }
        }
        rule.onNodeWithText("Frosted").assertExists()
        rule.runOnIdle {
            assertTrue(list.canScrollBackward)
            assertTrue(AmbientClock.Shared.isScrolling)
            finish.complete(Unit)
        }

        rule.mainClock.advanceTimeBy(GlassScrollSettleMillis + 100)
        rule.onNodeWithText("Liquid").assertExists()
    }
}
