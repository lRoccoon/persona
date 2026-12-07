package persona.spacepro.ui

import android.content.ClipData
import android.graphics.Bitmap
import android.content.ClipboardManager
import android.content.Context
import androidx.compose.foundation.Image
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import com.google.zxing.BarcodeFormat
import com.google.zxing.EncodeHintType
import com.google.zxing.qrcode.QRCodeWriter
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Switch
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.core.contracts.api.LocalProxyRoute
import persona.core.contracts.api.SshHostKey
import persona.core.contracts.api.SshRoute
import persona.core.contracts.api.TunnelProblem
import persona.core.contracts.api.TunnelState
import persona.spacepro.R
import persona.spacepro.tunnel.SshTunnelForm

/** A field of Settings › Connection › SSH tunnel. */
enum class SshField { Host, Port, User, TargetHost, TargetPort }

/** What Settings › Connection › SSH tunnel asks the controller for. */
class SshTunnelActions(
    /** The section opened: the device key is made the first time. */
    val onOpen: () -> Unit,
    val onEdit: (SshField, String) -> Unit,
    val onAlways: (Boolean) -> Unit,
    /** The key: the server key the user just confirmed; null for a plain test. */
    val onTestAndSave: (SshHostKey?) -> Unit,
    val onDismissQuestion: () -> Unit,
    val onDelete: () -> Unit,
)

/**
 * Settings › Connection › SSH tunnel (docs/android/pico-space-pro.md "Connecting through an SSH tunnel"): the phone's SSH
 * tunnel page in one collapsible block, closed until opened, under the pairing form so it can be set up before pairing.
 */
@Composable
internal fun SshTunnelSection(form: SshTunnelForm, actions: SshTunnelActions) {
    val palette = LocalSpatialPalette.current
    var open by rememberSaveable { mutableStateOf(false) }
    var confirmDelete by rememberSaveable { mutableStateOf(false) }
    if (open) LaunchedEffect(Unit) { actions.onOpen() }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset, radius = SpatialTokens.ControlRadius),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .defaultMinSize(minHeight = SpatialTokens.HitMin)
                .clickable(role = Role.Button) { open = !open }
                .padding(horizontal = 16.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(text = stringResource(R.string.spacepro_ssh_title), style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelPrimary)
            Spacer(modifier = Modifier.weight(1f))
            Text(text = summary(form), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary, maxLines = 1)
            Box(modifier = Modifier.rotate(if (open) 90f else 0f)) { SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right) }
        }
        if (!open) return@Column
        Column(
            modifier = Modifier.fillMaxWidth().padding(start = 16.dp, end = 16.dp, bottom = 16.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Footnote(stringResource(R.string.spacepro_ssh_intro))
            statusText(form)?.let { (text, failed) ->
                Text(text = text, style = spatialMetaStyle(), color = if (failed) palette.dangerAccent else palette.accent)
            }

            Label(stringResource(R.string.spacepro_ssh_server))
            Field(form.host, stringResource(R.string.spacepro_ssh_host), KeyboardType.Uri, Modifier.fillMaxWidth()) { actions.onEdit(SshField.Host, it) }
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                Field(form.port, "22", KeyboardType.Number, Modifier.width(140.dp)) { actions.onEdit(SshField.Port, it) }
                Field(form.user, stringResource(R.string.spacepro_ssh_username_hint), KeyboardType.Ascii, Modifier.weight(1f)) {
                    actions.onEdit(SshField.User, it)
                }
            }
            Footnote(stringResource(R.string.spacepro_ssh_server_footer))

            Label(stringResource(R.string.spacepro_ssh_target))
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                Field(form.targetHost, SshRoute.DEFAULT_TARGET_HOST, KeyboardType.Uri, Modifier.weight(1f)) {
                    actions.onEdit(SshField.TargetHost, it)
                }
                Field(form.targetPort, SshRoute.DEFAULT_TARGET_PORT.toString(), KeyboardType.Number, Modifier.width(140.dp)) {
                    actions.onEdit(SshField.TargetPort, it)
                }
            }
            Footnote(stringResource(R.string.spacepro_ssh_target_footer))

            Label(stringResource(R.string.spacepro_ssh_device_key))
            when {
                form.keyUnavailable -> Text(stringResource(R.string.spacepro_ssh_key_unavailable), style = spatialMetaStyle(), color = palette.dangerAccent)
                else -> form.authorizedKeysLine?.let { AuthorizedKeysLine(it) }
            }
            Footnote(stringResource(R.string.spacepro_ssh_key_footer))

            form.pinned?.let { pinned ->
                Label(stringResource(R.string.spacepro_ssh_fingerprint))
                Text(
                    text = stringResource(R.string.spacepro_ssh_verified_algorithm, pinned.hostKeyAlgorithm.orEmpty()) + "\n" + pinned.hostKey.orEmpty(),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                )
            }

            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                Text(stringResource(R.string.spacepro_ssh_always), style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelPrimary,
                    modifier = Modifier.weight(1f))
                Switch(checked = form.always, onCheckedChange = actions.onAlways, modifier = Modifier.spatialHitTarget())
            }
            Footnote(stringResource(R.string.spacepro_ssh_always_footer))

            form.question?.let { question -> HostKeyQuestion(question, actions) }
            problemText(form)?.let { Text(text = it, style = spatialMetaStyle(), color = palette.dangerAccent) }
            if (form.justSaved) Text(text = stringResource(R.string.spacepro_ssh_saved), style = spatialMetaStyle(), color = palette.positiveText)

            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                Button(
                    onClick = { actions.onTestAndSave(null) },
                    enabled = form.canTest,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = PicoTheme.colorScheme.fillPrimary,
                        contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                    ),
                ) {
                    Text(stringResource(if (form.testing) R.string.spacepro_ssh_testing else R.string.spacepro_ssh_test_save), style = spatialBodyStyle(), maxLines = 1)
                }
                if (form.saved != null) {
                    Spacer(modifier = Modifier.weight(1f))
                    Button(
                        onClick = { confirmDelete = true },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(containerColor = palette.dangerContainer, contentColor = palette.dangerAccent),
                    ) {
                        Text(stringResource(R.string.spacepro_ssh_delete), style = spatialBodyStyle(), maxLines = 1)
                    }
                }
            }
            Footnote(stringResource(R.string.spacepro_ssh_test_footer))

            if (confirmDelete && form.saved != null) {
                Prompt(
                    title = stringResource(R.string.spacepro_ssh_delete_title),
                    body = stringResource(R.string.spacepro_ssh_delete_body),
                    confirm = stringResource(R.string.spacepro_ssh_delete_confirm),
                    destructive = true,
                    onCancel = { confirmDelete = false },
                    onConfirm = {
                        confirmDelete = false
                        actions.onDelete()
                    },
                )
            }
        }
    }
}

@Composable
private fun HostKeyQuestion(question: TunnelProblem, actions: SshTunnelActions) {
    when (question) {
        is TunnelProblem.HostKeyUnknown -> Prompt(
            title = stringResource(R.string.spacepro_ssh_verify_title),
            body = stringResource(R.string.spacepro_ssh_verify_body, question.key.algorithm, question.key.fingerprint),
            confirm = stringResource(R.string.spacepro_ssh_trust_save),
            destructive = false,
            onCancel = actions.onDismissQuestion,
            onConfirm = { actions.onTestAndSave(question.key) },
        )
        is TunnelProblem.HostKeyChanged -> Prompt(
            title = stringResource(R.string.spacepro_ssh_changed_title),
            body = stringResource(R.string.spacepro_ssh_changed_body, question.pinned, question.key.fingerprint),
            confirm = stringResource(R.string.spacepro_ssh_trust_new),
            destructive = true,
            onCancel = actions.onDismissQuestion,
            onConfirm = { actions.onTestAndSave(question.key) },
        )
        else -> Unit
    }
}

/** An inline confirmation in the reading surface; the headset has no dialogs over a spatial panel. */
@Composable
private fun Prompt(title: String, body: String, confirm: String, destructive: Boolean, onCancel: () -> Unit, onConfirm: () -> Unit) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.cautionContainer, radius = SpatialTokens.ControlRadius)
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(text = title, style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelPrimary)
        Text(text = body, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
        Row(modifier = Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
            Button(onClick = onCancel, size = ButtonDefaults.Regular, modifier = Modifier.spatialHitTarget()) {
                Text(text = stringResource(R.string.spacepro_cancel), style = spatialBodyStyle(), maxLines = 1)
            }
            Spacer(modifier = Modifier.weight(1f))
            Button(
                onClick = onConfirm,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = if (destructive) ButtonDefaults.buttonColors(containerColor = palette.dangerContainer, contentColor = palette.dangerAccent)
                else ButtonDefaults.buttonColors(containerColor = PicoTheme.colorScheme.fillPrimary, contentColor = PicoTheme.colorScheme.labelPrimaryLight),
            ) {
                Text(text = confirm, style = spatialBodyStyle(), maxLines = 1)
            }
        }
    }
}

/**
 * The line for the server, copied or shown as a QR code: in a headset the clipboard rarely reaches the server's
 * `authorized_keys`, and a phone's camera turns the code back into the line.
 */
@Composable
private fun AuthorizedKeysLine(line: String) {
    val context = LocalContext.current
    var copied by rememberSaveable(line) { mutableStateOf(false) }
    var showQr by rememberSaveable { mutableStateOf(false) }
    Text(text = line, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelPrimary)
    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
        Button(
            onClick = {
                val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                clipboard?.setPrimaryClip(ClipData.newPlainText("authorized_keys", line))
                copied = clipboard != null
            },
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialHitTarget(),
        ) {
            Text(stringResource(if (copied) R.string.spacepro_ssh_copied else R.string.spacepro_ssh_copy_line), style = spatialBodyStyle(), maxLines = 1)
        }
        Button(onClick = { showQr = !showQr }, size = ButtonDefaults.Regular, modifier = Modifier.spatialHitTarget()) {
            Text(stringResource(if (showQr) R.string.spacepro_ssh_hide_qr else R.string.spacepro_ssh_show_qr), style = spatialBodyStyle(), maxLines = 1)
        }
    }
    if (showQr) {
        val code = remember(line) { qrCode(line) }
        Image(
            bitmap = code,
            contentDescription = stringResource(R.string.spacepro_ssh_qr_description),
            modifier = Modifier.size(SSH_QR_SIZE),
        )
        Footnote(stringResource(R.string.spacepro_ssh_qr_hint))
    }
}

/** Dark modules on white with a quiet zone, whatever the theme: what phone cameras read. */
private fun qrCode(text: String): ImageBitmap {
    val matrix = QRCodeWriter().encode(text, BarcodeFormat.QR_CODE, SSH_QR_PIXELS, SSH_QR_PIXELS, mapOf(EncodeHintType.MARGIN to 2))
    val pixels = IntArray(matrix.width * matrix.height) { index ->
        if (matrix[index % matrix.width, index / matrix.width]) android.graphics.Color.BLACK else android.graphics.Color.WHITE
    }
    return Bitmap.createBitmap(pixels, matrix.width, matrix.height, Bitmap.Config.ARGB_8888).asImageBitmap()
}

private const val SSH_QR_PIXELS = 480
private val SSH_QR_SIZE = 240.dp

@Composable
private fun Field(value: String, placeholder: String, keyboard: KeyboardType, modifier: Modifier = Modifier, onChange: (String) -> Unit) {
    TextField(
        value = value,
        onValueChange = onChange,
        modifier = modifier.defaultMinSize(minHeight = SpatialTokens.HitMin),
        placeholder = { Text(text = placeholder, style = spatialMetaStyle()) },
        keyboardOptions = KeyboardOptions(keyboardType = keyboard, autoCorrectEnabled = false),
        singleLine = true,
    )
}

@Composable
private fun Label(text: String) =
    Text(text = text, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)

@Composable
private fun Footnote(text: String) =
    Text(text = text, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelTertiary)

@Composable
private fun summary(form: SshTunnelForm): String {
    val saved = form.saved?.takeIf { it.usable } ?: return stringResource(R.string.spacepro_ssh_not_set)
    return stringResource(if (saved.always) R.string.spacepro_ssh_summary_always else R.string.spacepro_ssh_summary_fallback, saved.label)
}

/** The tunnel's state for a saved route, and whether it is a failure. */
@Composable
private fun statusText(form: SshTunnelForm): Pair<String, Boolean>? {
    val saved = form.saved?.takeIf { it.usable } ?: return null
    val status = form.status
    return when (val state = status.state) {
        is TunnelState.Down -> stringResource(R.string.spacepro_ssh_last_failure, tunnelProblemText(state.problem, saved)) to true
        TunnelState.Starting -> stringResource(R.string.spacepro_ssh_status_connecting) to false
        TunnelState.Up -> stringResource(if (status.routed) R.string.spacepro_ssh_status_connected else R.string.spacepro_ssh_status_connecting) to false
        null -> stringResource(if (status.online) R.string.spacepro_ssh_status_not_in_use else R.string.spacepro_ssh_status_not_connected) to false
    }
}

@Composable
private fun problemText(form: SshTunnelForm): String? = when {
    form.saveFailed -> stringResource(R.string.spacepro_ssh_save_failed)
    form.problem != null -> tunnelProblemText(form.problem, form.route ?: form.saved)
    else -> null
}

/** The phone's wording (`feature/settings` `tunnelProblemText`) for the problems an SSH tunnel can have. */
@Composable
internal fun tunnelProblemText(problem: TunnelProblem, ssh: SshRoute?): String = when (problem) {
    is TunnelProblem.SshUnreachable ->
        stringResource(R.string.spacepro_ssh_problem_unreachable, ssh?.host.orEmpty(), (ssh?.port ?: 22).toString(), problem.detail)
    is TunnelProblem.HostKeyUnknown -> stringResource(R.string.spacepro_ssh_problem_host_key_unknown)
    is TunnelProblem.HostKeyChanged -> stringResource(R.string.spacepro_ssh_problem_host_key_changed)
    TunnelProblem.NotAuthorized -> stringResource(R.string.spacepro_ssh_problem_not_authorized, ssh?.user.orEmpty())
    is TunnelProblem.Handshake -> stringResource(R.string.spacepro_ssh_problem_handshake, problem.detail)
    is TunnelProblem.TargetRefused -> stringResource(R.string.spacepro_ssh_problem_target_refused,
        ssh?.let { LocalProxyRoute.bracketed(it.targetHost) + ":" + it.targetPort }.orEmpty(), problem.detail)
    TunnelProblem.SshTimedOut -> stringResource(R.string.spacepro_ssh_problem_timed_out)
    TunnelProblem.KeyUnavailable -> stringResource(R.string.spacepro_ssh_key_unavailable)
    TunnelProblem.Stopped -> stringResource(R.string.spacepro_ssh_problem_stopped)
    // Local proxy problems: Space Pro has no local proxy.
    else -> problem.toString()
}
