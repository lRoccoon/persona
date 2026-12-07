package persona.feature.agents

import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.api.CurrentAssistant
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JNotice
import persona.core.designsystem.Status
import persona.core.designsystem.offline
import persona.core.domain.tasks.TasksStore

internal class TodoHistoryControls(
    val loading: Boolean,
    val failed: Boolean,
    val load: () -> Unit,
) {
    fun loadOnOpen() {
        if (!loading && !failed) load()
    }
}

@Composable
internal fun todoHistoryControls(tasks: TasksStore?, assistant: CurrentAssistant?): TodoHistoryControls? {
    if (tasks == null || assistant?.offline != null) return null
    val state = tasks.todoHistory.collectAsStateWithLifecycle().value
    val owners = state.managers.filterTo(HashSet()) { assistant == null || assistant.owns(it) }
    if (owners.isEmpty()) return null
    return TodoHistoryControls(
        loading = state.loading,
        failed = state.failedManagers.any { it in owners },
        load = { tasks.loadOlderTodos(owners) },
    )
}

internal fun LazyListScope.todoHistoryFooter(key: String, controls: TodoHistoryControls?) {
    if (controls != null) {
        item(key = "todo-history:$key") {
            TodoHistoryAction(controls, Modifier.testTag("todo-history-$key"))
        }
    }
}

@Composable
internal fun TodoHistoryAction(controls: TodoHistoryControls, modifier: Modifier = Modifier) {
    if (controls.failed && !controls.loading) {
        JNotice(
            text = stringResource(R.string.agents_todo_history_failed),
            modifier = modifier,
            status = Status.NeedsYou,
            actionLabel = stringResource(persona.core.designsystem.R.string.designsystem_retry),
            onAction = controls.load,
        )
    } else {
        JButton(
            text = stringResource(R.string.agents_todo_history_more),
            onClick = controls.load,
            modifier = modifier,
            kind = JButtonKind.Secondary,
            loading = controls.loading,
            loadingText = stringResource(R.string.agents_todo_history_loading),
        )
    }
}
