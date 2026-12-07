package persona.feature.chat

import androidx.compose.material3.Button
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ReplyDisclosuresTest {
    @get:Rule val rule = createComposeRule()

    @Test fun anExpandedCodeControlSurvivesRecompositionInAnotherRowAndFoldsAfterReplacement() {
        val initial = "Original example"
        val code = mutableStateOf(initial)
        val location = mutableStateOf("lazy row")
        val disclosures = ReplyDisclosures(mutableStateMapOf(), "reply-block:example:0:0")
        rule.setContent {
            key(location.value) {
                CompositionLocalProvider(LocalReplyDisclosures provides disclosures) {
                    val control = rememberReplyDisclosure("code", code.value)
                    Button(onClick = { control.setOpen(true) }) { Text(if (control.open) "Expanded" else "Folded") }
                }
            }
        }

        rule.onNodeWithText("Folded").performClick()
        rule.onNodeWithText("Expanded").assertExists()
        rule.runOnIdle { location.value = "selection row" }
        rule.onNodeWithText("Expanded").assertExists()

        rule.runOnIdle { code.value = "Revised example" }
        rule.onNodeWithText("Folded").assertExists()
        rule.runOnIdle { code.value = initial }
        rule.onNodeWithText("Folded").assertExists()
    }
}
