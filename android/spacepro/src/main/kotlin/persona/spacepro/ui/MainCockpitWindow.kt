package persona.spacepro.ui

import androidx.annotation.DrawableRes
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.Crossfade
import androidx.compose.animation.core.tween
import androidx.compose.animation.expandHorizontally
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.shrinkHorizontally
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Divider
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.LocalContentColor
import com.pico.spatial.ui.design.NumberBadge
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TitleBar
import com.pico.spatial.ui.design.windows.Subwindow
import com.pico.spatial.ui.design.windows.SubwindowPlacement
import com.pico.spatial.ui.design.windows.TabBar
import com.pico.spatial.ui.design.windows.Toolbar
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.platform.ViewPoint
import kotlinx.coroutines.delay
import persona.core.contracts.Machine
import persona.core.contracts.api.ConnectionState
import persona.spacepro.R
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.pairing.QrPairingScanActivity
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SettingsSection
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowTab
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.tunnel.SshTunnelForm

private enum class MainContentSlot {
    Connect,
    Session,
    Settings,
    WebParity,
    Assistant,
    Agents,
}

@Composable
fun MainCockpitWindow(
    controller: SpatialAppController,
    modifier: Modifier = Modifier,
) {
    val state by controller.state.collectAsState()
    CockpitContent(
        state = state,
        controller = controller,
        modifier = modifier,
    )
}

@Composable
private fun CockpitContent(
    state: SpatialUiState,
    controller: SpatialAppController,
    modifier: Modifier,
) {
    val context = LocalContext.current
    val hostView = LocalView.current
    val palette = LocalSpatialPalette.current
    val isRtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    val photoActions = remember(controller, context) {
        PhotoComposerActions(
            onAttach = { key -> controller.attachPhoto(context, key) },
            onRemove = controller::removePendingPhoto,
            onRetry = { key, id -> controller.retryPendingPhoto(context, key, id) },
        )
    }
    val followPoints = remember(isRtl) {
        setOf(ViewPoint.Front, if (isRtl) ViewPoint.Right else ViewPoint.Left)
    }

    val activeSlot = when {
        state.settingsOpen -> MainContentSlot.Settings
        state.workspaceMode == WorkspaceMode.Unpaired -> MainContentSlot.Connect
        state.primaryDestination == PrimaryDestination.Agents && state.subwindowMode is SubwindowMode.AgentInspector -> MainContentSlot.Session
        state.primaryDestination == PrimaryDestination.Assistant && state.activeWebDestination != null ->
            MainContentSlot.WebParity
        state.primaryDestination == PrimaryDestination.Assistant -> MainContentSlot.Assistant
        else -> MainContentSlot.Agents
    }

    Box(
        modifier = modifier
            .fillMaxSize()
            .adaptiveGlassSurface(
                fill = palette.windowGlass,
                rim = palette.rimLight,
                radius = SpatialTokens.WindowRadius,
            ),
    ) {
        Row(modifier = Modifier.fillMaxSize()) {
            AnimatedVisibility(
                visible = state.workspaceMode != WorkspaceMode.Unpaired && !state.sidebarCollapsed,
                enter = fadeIn(tween(180)) + expandHorizontally(tween(220)),
                exit = fadeOut(tween(150)) + shrinkHorizontally(tween(200)),
            ) {
                CockpitContextPane(
                    state = state,
                    controller = controller,
                    onOpenRemoteScreen = { machine -> controller.openRemoteScreenWindow(context, machine) },
                )
            }

            Column(
                modifier = Modifier
                    .weight(1f)
                    .fillMaxHeight()
                    .padding(SpatialTokens.CardInset)
                    .clip(RoundedCornerShape(SpatialTokens.CardRadius))
                    .background(palette.canvasSurface),
            ) {
                if (activeSlot != MainContentSlot.Session && activeSlot != MainContentSlot.Connect) CockpitTitleBar(
                    state = state,
                    activeSlot = activeSlot,
                    onCloseSettings = controller::closeSettings,
                    onCloseWebDestination = { controller.openHubWebDestination(null) },
                    onExitDemo = controller::exitDemo,
                    onOverview = {
                        if (state.overviewWindowOpen) PicoOsHooks.recallOverviewWindow(context)
                        else PicoOsHooks.openOverviewWindow(context)
                    },
                    onToggleSidebar = { controller.toggleSidebarCollapsed(context) },
                )

                // Hub notices first; a photo problem (#21529) or permission receipt shows in the same strip.
                val photoNoticeText = state.photoNotice?.let { stringResource(photoFailureTextRes(it)) }
                val receiptNoticeText = state.approvalReceipt?.let { formatApprovalReceipt(it) }
                val notice = state.bannerNotice?.let { localizedNotice(it) } ?: photoNoticeText ?: receiptNoticeText
                AnimatedVisibility(visible = notice != null) {
                    notice?.let {
                        NoticeStrip(notice = it, onDismiss = controller::dismissBannerNotice)
                    }
                }

                Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                    Crossfade(
                        targetState = activeSlot,
                        animationSpec = tween(durationMillis = 180),
                        label = "main_slot_crossfade",
                    ) { slot ->
                        when (slot) {
                            MainContentSlot.Session -> {
                                val mode = state.subwindowMode as? SubwindowMode.AgentInspector
                                if (mode != null) CockpitDetail(state, controller, mode, photoActions, onClose = controller::closeSubwindow)
                            }
                            MainContentSlot.Connect -> ConnectionWelcome(
                                state = state,
                                onConnect = { controller.connectDetectedLocalHub(context) },
                                onRetry = controller::probeLocalMacHub,
                                onOtherMethods = controller::openManualPairingSettings,
                            )
                            MainContentSlot.Settings -> {
                                val sshTunnel by controller.sshTunnelView.collectAsState(initial = SshTunnelForm())
                                val sshActions = remember(controller) {
                                    SshTunnelActions(
                                        onOpen = controller::loadSshKey,
                                        onEdit = { field, value ->
                                            when (field) {
                                                SshField.Host -> controller.editSshTunnel(host = value)
                                                SshField.Port -> controller.editSshTunnel(port = value)
                                                SshField.User -> controller.editSshTunnel(user = value)
                                                SshField.TargetHost -> controller.editSshTunnel(targetHost = value)
                                                SshField.TargetPort -> controller.editSshTunnel(targetPort = value)
                                            }
                                        },
                                        onAlways = controller::setSshAlways,
                                        onTestAndSave = controller::testAndSaveSshTunnel,
                                        onDismissQuestion = controller::dismissSshQuestion,
                                        onDelete = controller::deleteSshTunnel,
                                    )
                                }
                                SettingsPane(
                                state = state,
                                onSelectSection = controller::selectSettingsSection,
                                onUpdateLink = controller::updatePairingLinkInput,
                                onUpdateToken = controller::updatePairingTokenInput,
                                onConnectHub = { controller.pairFromInputs(context) },
                                onConnectDetectedLocalHub = { controller.connectDetectedLocalHub(context) },
                                onRetryLocalProbe = controller::probeLocalMacHub,
                                onStartPasswordLogin = { address -> controller.startPasswordLogin(context, address) },
                                onDisconnectHub = { controller.disconnectHub(context) },
                                onReconnect = controller::reconnectHub,
                                onConfirmPendingPairLink = { controller.confirmPendingPairLink(context) },
                                onDismissPendingPairLink = controller::dismissPendingPairLink,
                                onScanQr = { QrPairingScanActivity.launch(context) },
                                onExitDemo = controller::exitDemo,
                                onSelectLanguage = { tag -> controller.setLanguageSelection(context, tag) },
                                onSelectAppearance = { appearance -> controller.setSpatialAppearance(context, appearance) },
                                onLaunchSystemQr = {
                                    if (!PicoOsHooks.launchPicoSystemQrCenter(context)) {
                                        QrPairingScanActivity.launch(context)
                                    }
                                },
                                onOpenVoiceOrb = { PicoOsHooks.openVoiceOrbWindow(context) },
                                sshTunnel = sshTunnel,
                                sshActions = sshActions,
                            )
                            }

                            MainContentSlot.WebParity -> {
                                val dest = state.activeWebDestination ?: HubWebDestination.Inbox
                                HubParityWebPane(
                                    destination = dest,
                                    state = state,
                                    onOpenConnectionSettings = {
                                        controller.openHubWebDestination(null)
                                        controller.openSettings(SettingsSection.Connection)
                                    },
                                )
                            }

                            MainContentSlot.Assistant -> AssistantPane(
                                state = state,
                                voiceMeterFlow = controller.voiceMeter,
                                onStartDictation = { key, view -> controller.startInlineDictation(context, key, view) },
                                onStopDictation = controller::stopInlineDictation,
                                onCancelDictation = controller::cancelInlineDictation,
                                onUpdateDraft = controller::updateDraft,
                                onSendMessage = controller::sendMessage,
                                onSendQuickPrompt = controller::sendQuickPrompt,
                                onToggleToolGroup = controller::toggleToolGroupExpanded,
                                onRetryItems = controller::retrySessionItems,
                                photoActions = photoActions,
                            )

                            MainContentSlot.Agents -> AgentsPane(
                                state = state,
                                onSelectFilter = controller::selectAgentFilter,
                                onInspectSession = { key -> controller.openAgentInSubwindow(key, SubwindowTab.Chat) },
                                onPopOutSession = { key -> controller.popOutAgentWindow(context, key) },
                                onOpenRemoteScreen = { machine -> controller.openRemoteScreenWindow(context, machine) },
                                loadLaunchers = controller::quickAgentLaunchers,
                                onStartQuickAgent = { machineId, launcher ->
                                    controller.startQuickAgentSession(machineId, launcher.agentType, launcherName = launcher.name)
                                },
                                onOpenConnectionSettings = controller::openManualPairingSettings,
                            )
                        }
                    }
                }
            }
        }

        // Super Rule 3 & docs/apple/vision.md: Assistant and Agents are the only primary destinations in TabBar.
        // PICO OS TabBar's own glass pill follows OS dark mode, so unselected icon ink tracks system dark theme.
        val assistantTabLabel = stringResource(R.string.spacepro_nav_assistant)
        val agentsTabLabel = stringResource(R.string.spacepro_nav_agents)
        val assistantSelected = !state.settingsOpen && state.primaryDestination == PrimaryDestination.Assistant
        val agentsSelected = !state.settingsOpen && state.primaryDestination == PrimaryDestination.Agents
        val unselectedTabInk = if (isSystemInDarkTheme()) Color(0xFFF2F2F2) else Color(0xFF1A1C20)
        if (state.workspaceMode != WorkspaceMode.Unpaired) TabBar(followViewpoints = followPoints) {
            item(
                selected = assistantSelected,
                onClick = {
                    controller.selectPrimaryDestination(PrimaryDestination.Assistant)
                },
                modifier = Modifier.semantics(mergeDescendants = true) {
                    contentDescription = assistantTabLabel
                    role = Role.Tab
                },
                mainContent = {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_assistant),
                        contentDescription = null,
                        tint = if (assistantSelected) Color.White else unselectedTabInk,
                    )
                },
                badge = if (state.assistantNeedsYouCount > 0) {
                    { NumberBadge(number = state.assistantNeedsYouCount) }
                } else null,
                supportContent = { Text(text = assistantTabLabel, style = spatialMetaStyle()) },
            )
            item(
                selected = agentsSelected,
                onClick = {
                    controller.selectPrimaryDestination(PrimaryDestination.Agents)
                },
                modifier = Modifier.semantics(mergeDescendants = true) {
                    contentDescription = agentsTabLabel
                    role = Role.Tab
                },
                mainContent = {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_agents),
                        contentDescription = null,
                        tint = if (agentsSelected) Color.White else unselectedTabInk,
                    )
                },
                badge = if (state.agentNeedsYouCount > 0) {
                    { NumberBadge(number = state.agentNeedsYouCount) }
                } else null,
                supportContent = { Text(text = agentsTabLabel, style = spatialMetaStyle()) },
            )
        }

        if (state.subwindowMode is SubwindowMode.NeedsYouReviewer) {
            Subwindow(
                followViewpoints = setOf(ViewPoint.Front, ViewPoint.Right),
                placement = SubwindowPlacement.Right,
            ) {
                CockpitDetail(state, controller, state.subwindowMode, photoActions, onClose = controller::closeSubwindow)
            }
        }

        // Canonical Persona visionOS / PICO OS 6 bottom "Needs You" ornament (hidden when count == 0).
        VisionNeedsYouOrnament(
            waitingCount = state.needsYouCount,
            followPoints = followPoints,
            onGo = controller::reviewNextNeedsYou,
        )
    }
}

@Composable
private fun CockpitDetail(
    state: SpatialUiState,
    controller: SpatialAppController,
    mode: SubwindowMode,
    photoActions: PhotoComposerActions,
    onClose: () -> Unit,
) {
    val context = LocalContext.current
    CompanionSubwindowContent(
        state = state,
        voiceMeterFlow = controller.voiceMeter,
        mode = mode,
        onClose = onClose,
        onSwitchTab = controller::switchSubwindowTab,
        onPopOutAgent = { key -> controller.popOutAgentWindow(context, key) },
        onInterruptSession = controller::interruptSession,
        onSendTerminalKeys = controller::sendTerminalKeys,
        onTerminalViewport = controller::setTerminalViewport,
        onTerminalPanelGone = controller::releaseTerminalViewport,
        onStartDictation = { key, view -> controller.startInlineDictation(context, key, view) },
        onStopDictation = controller::stopInlineDictation,
        onCancelDictation = controller::cancelInlineDictation,
        onUpdateDraft = controller::updateDraft,
        onSendMessage = controller::sendMessage,
        onSendQuickPrompt = controller::sendQuickPrompt,
        onToggleToolGroup = controller::toggleToolGroupExpanded,
        photoActions = photoActions,
        onMarkPlanRead = controller::markPlanReviewed,
        onResolveInteraction = controller::resolveInteraction,
        onRetryItems = controller::retrySessionItems,
        onToggleSessionReviewPicker = controller::toggleSessionReviewPicker,
        onRefreshSessionReview = controller::refreshSessionReview,
        onStartSessionReview = controller::startSessionReview,
        onCloseSessionReviewPicker = controller::closeSessionReviewPicker,
    )
}

@Composable
private fun CockpitContextPane(
    state: SpatialUiState,
    controller: SpatialAppController,
    onOpenRemoteScreen: (Machine) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var workspaceExpanded by rememberSaveable { mutableStateOf(false) }
    val workspaceItems = remember {
        listOf(
            HubWebDestination.Inbox,
            HubWebDestination.Todos,
            HubWebDestination.Knowledge,
            HubWebDestination.TokenUsage,
            HubWebDestination.Machines,
            HubWebDestination.Extensions,
        )
    }

    Column(
        modifier = Modifier
            .fillMaxHeight()
            .width(280.dp)
            .padding(start = SpatialTokens.CardInset, top = SpatialTokens.CardInset, bottom = SpatialTokens.CardInset)
            .adaptiveGlassSurface(
                fill = palette.sidebarGlass,
                rim = palette.rimLight,
                radius = SpatialTokens.CardRadius,
            )
            .padding(SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        val context = LocalContext.current
        BrandStatusHeader(
            state = state,
            onCollapseSidebar = { controller.toggleSidebarCollapsed(context) },
        )

        val activeAssistantKey = state.activeAssistantSession?.key
        val actionableBySession = state.actionableCountBySession
        val actionableByMachine = state.actionableCountByMachine

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(vertical = 2.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            if (state.primaryDestination == PrimaryDestination.Assistant) {
                val computerSessions = state.agentSessions
                if (computerSessions.isNotEmpty()) {
                    item(key = "computer-sessions") {
                        SidebarSectionHeader(stringResource(R.string.spacepro_computer_sessions))
                    }
                    items(computerSessions.take(3), key = { "agent-${it.key.path}" }) { session ->
                        ContextPaneRow(
                            label = session.displayTitle,
                            detail = listOfNotNull(
                                session.agentLabel.takeIf(String::isNotBlank),
                                state.machines.firstOrNull { it.id == session.machineId }?.displayName,
                            ).joinToString(" · "),
                            selected = false,
                            leading = { SessionMark(R.drawable.ic_lucide_terminal) },
                            onClick = {
                                controller.openAgentInSubwindow(session.key, SubwindowTab.Chat)
                            },
                        )
                    }
                    item(key = "all-sessions") {
                        ContextPaneRow(stringResource(R.string.spacepro_all_sessions), selected = false,
                            leading = { SpatialLeadingIcon(R.drawable.ic_lucide_messages_square, tint = PicoTheme.colorScheme.labelSecondary) },
                            trailing = { SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right) },
                            onClick = { controller.selectPrimaryDestination(PrimaryDestination.Agents) })
                    }
                }
                val sessions = state.assistantSessions
                if (sessions.isNotEmpty()) {
                    item(key = "assistant-header") {
                        SidebarSectionHeader(text = stringResource(R.string.spacepro_recent_chats))
                    }
                    items(sessions.take(6), key = { "asst-${it.key.path}" }) { session ->
                        val isMain = session.sessionId == state.mainAssistantSessionId
                        val title = if (isMain) stringResource(R.string.spacepro_main_chat) else session.displayTitle
                        val pendingCount = actionableBySession[session.key] ?: 0
                        val isSelected = !state.settingsOpen &&
                            state.activeWebDestination == null &&
                            activeAssistantKey == session.key
                        ContextPaneRow(
                            label = title,
                            selected = isSelected,
                            leading = { SessionMark(R.drawable.ic_lucide_message_circle) },
                            trailing = if (pendingCount > 0) {
                                { CountPill(count = pendingCount, accent = palette.needsYouText) }
                            } else null,
                            onClick = {
                                controller.openHubWebDestination(null)
                                controller.selectAssistantSession(session.key)
                            },
                        )
                    }
                }

                item(key = "workspace-section") {
                    ContextPaneRow(
                        label = stringResource(R.string.spacepro_section_workspace),
                        selected = false,
                        leading = { SpatialLeadingIcon(R.drawable.ic_spacepro_folder) },
                        trailing = {
                            val label = if (workspaceExpanded) R.string.spacepro_collapse else R.string.spacepro_expand
                            Text(stringResource(label), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
                        },
                        onClick = { workspaceExpanded = !workspaceExpanded },
                    )
                }

                if (workspaceExpanded) items(workspaceItems, key = { "ws-${it.name}" }) { dest ->
                    val badgeMeta = workspaceBadgeMeta(state, dest)
                    val isSelected = !state.settingsOpen && state.activeWebDestination == dest
                    ContextPaneRow(
                        label = stringResource(hubWebDestinationTitleRes(dest)),
                        selected = isSelected,
                        leading = {
                            Icon(
                                painter = painterResource(hubWebDestinationIconRes(dest)),
                                contentDescription = null,
                                modifier = Modifier.size(20.dp),
                                tint = if (isSelected) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelSecondary,
                            )
                        },
                        trailing = badgeMeta?.let { meta ->
                            {
                                Text(
                                    text = meta,
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                        },
                        onClick = {
                            controller.closeSettings()
                            controller.openHubWebDestination(dest)
                        },
                    )
                }
            } else {
                item(key = "computers-header") {
                    SidebarSectionHeader(text = stringResource(R.string.spacepro_computers_heading))
                }
                item(key = "computers-all") {
                    ContextPaneRow(
                        label = stringResource(R.string.spacepro_all_computers),
                        selected = !state.settingsOpen && state.selectedMachineFilterId == null,
                        trailing = if (state.agentSessions.isNotEmpty()) {
                            {
                                Text(
                                    text = state.agentSessions.size.toString(),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                        } else null,
                        onClick = { controller.selectMachineFilter(null) },
                    )
                }
                items(state.machines, key = { "machine-${it.id}" }) { machine ->
                    val machinePending = actionableByMachine[machine.id] ?: 0
                    ContextPaneRow(
                        label = machine.displayName,
                        selected = !state.settingsOpen && state.selectedMachineFilterId == machine.id,
                        leading = {
                            StatusDot(
                                color = if (machine.online) palette.unreadDot else PicoTheme.colorScheme.labelQuaternary,
                                size = 9.dp,
                            )
                        },
                        trailing = {
                            Row(
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(6.dp),
                            ) {
                                if (machinePending > 0) {
                                    CountPill(count = machinePending, accent = palette.needsYouText)
                                }
                                SpatialSecondaryIconButton(
                                    onClick = { onOpenRemoteScreen(machine) },
                                    modifier = Modifier.spatialCompactHitTarget(),
                                ) {
                                    Icon(
                                        painter = painterResource(R.drawable.ic_spacepro_screen),
                                        contentDescription = stringResource(R.string.spacepro_open_remote_screen),
                                        modifier = Modifier.size(20.dp),
                                    )
                                }
                            }
                        },
                        onClick = { controller.selectMachineFilter(machine.id) },
                    )
                }
            }
        }

        Divider(modifier = Modifier.fillMaxWidth())
        ContextPaneRow(
            label = stringResource(R.string.spacepro_nav_settings),
            selected = state.settingsOpen,
            leading = {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_settings),
                    contentDescription = null,
                    modifier = Modifier.size(20.dp),
                    tint = if (state.settingsOpen) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelSecondary,
                )
            },
            onClick = {
                controller.openHubWebDestination(null)
                controller.openSettings(SettingsSection.Connection)
            },
        )
    }
}

@Composable
private fun BrandStatusHeader(
    state: SpatialUiState,
    onCollapseSidebar: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val (statusRes, dotColor) = when (val mode = state.workspaceMode) {
        WorkspaceMode.Unpaired -> when {
            state.autoPairingInProgress -> Pair(R.string.spacepro_connecting_badge, palette.accent)
            state.localHubProbe.detected -> Pair(R.string.spacepro_local_hub_detected_title, palette.unreadDot)
            state.localHubProbe.probing -> Pair(R.string.spacepro_connecting_badge, palette.accent)
            else -> Pair(R.string.spacepro_offline_badge, PicoTheme.colorScheme.labelTertiary)
        }
        WorkspaceMode.Demo -> Pair(R.string.spacepro_demo_badge, palette.accent)
        is WorkspaceMode.Live -> when (mode.connectionState) {
            ConnectionState.Online -> Pair(R.string.spacepro_hub_live_connected, palette.unreadDot)
            ConnectionState.Connecting -> Pair(R.string.spacepro_connecting_badge, palette.accent)
            else -> Pair(R.string.spacepro_offline_badge, PicoTheme.colorScheme.labelTertiary)
        }
    }
    val labelColor = if (dotColor == palette.unreadDot) palette.positiveText else PicoTheme.colorScheme.labelSecondary

    Row(
        modifier = Modifier.fillMaxWidth().padding(start = 8.dp, top = 2.dp, bottom = 2.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_app_name),
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
            )
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                StatusDot(color = dotColor, size = 8.dp)
                Text(
                    text = stringResource(statusRes),
                    style = spatialMetaStyle(),
                    color = labelColor,
                    maxLines = 1,
                )
            }
        }
        SpatialSecondaryIconButton(
            onClick = onCollapseSidebar,
            modifier = Modifier.spatialCompactHitTarget(),
        ) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_back),
                contentDescription = stringResource(R.string.spacepro_sidebar_hide),
                modifier = Modifier.size(18.dp),
            )
        }
    }
}

@Composable
private fun SidebarSectionHeader(text: String) {
    Text(
        text = text,
        style = spatialMetaStyle(),
        color = PicoTheme.colorScheme.labelSecondary,
        modifier = Modifier.padding(horizontal = 10.dp, vertical = 2.dp),
        maxLines = 1,
    )
}

private fun workspaceBadgeMeta(state: SpatialUiState, destination: HubWebDestination): String? = when (destination) {
    HubWebDestination.Inbox -> state.hubParity.openInboxCount.takeIf { it > 0 }?.toString()
    HubWebDestination.Todos -> state.hubParity.openTodosCount.takeIf { it > 0 }?.toString()
    HubWebDestination.TokenUsage -> state.hubParity.tokenUsage.todayTokens.takeIf { it > 0L }?.let(::formatCompactTokens)
    HubWebDestination.Machines -> state.machines.count { it.online }.takeIf { it > 0 }?.toString()
    HubWebDestination.Extensions -> state.hubParity.enabledExtensionsCount.takeIf { it > 0 }?.toString()
    HubWebDestination.Knowledge, HubWebDestination.Settings -> null
}

@Composable
private fun CountPill(
    count: Int,
    accent: androidx.compose.ui.graphics.Color,
) {
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(accent.copy(alpha = 0.22f))
            .padding(horizontal = 10.dp, vertical = 4.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = count.toString(),
            style = spatialMetaStyle(),
            color = accent,
            maxLines = 1,
        )
    }
}

@Composable
private fun ContextPaneRow(
    label: String,
    selected: Boolean,
    detail: String? = null,
    leading: (@Composable () -> Unit)? = null,
    trailing: (@Composable () -> Unit)? = null,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(if (selected) palette.selectedSurface else Color.Transparent)
            .spatialControlFocus()
            .spatialHoverEffect()
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        leading?.invoke()
        Column(modifier = Modifier.weight(1f)) {
            Text(label, style = if (detail == null) spatialBodyStyle() else spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if (detail != null) {
                Text(detail, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
        trailing?.invoke()
    }
}

@Composable
private fun CockpitTitleBar(
    state: SpatialUiState,
    activeSlot: MainContentSlot,
    onCloseSettings: () -> Unit,
    onCloseWebDestination: () -> Unit,
    onExitDemo: () -> Unit,
    onOverview: () -> Unit,
    onToggleSidebar: () -> Unit,
) {
    val titleText = when (activeSlot) {
        MainContentSlot.Settings -> stringResource(R.string.spacepro_nav_settings)
        MainContentSlot.WebParity -> stringResource(
            hubWebDestinationTitleRes(state.activeWebDestination ?: HubWebDestination.Inbox),
        )
        MainContentSlot.Assistant -> {
            val active = state.activeAssistantSession
            if (active == null || active.sessionId == state.mainAssistantSessionId) {
                stringResource(R.string.spacepro_main_chat)
            } else {
                active.displayTitle
            }
        }
        MainContentSlot.Agents -> stringResource(R.string.spacepro_computer_sessions)
        MainContentSlot.Connect, MainContentSlot.Session -> return
    }

    TitleBar(
        title = {
            Text(
                text = titleText,
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
            )
        },
        leadingActions = when (activeSlot) {
            MainContentSlot.Settings -> {
                {
                    SpatialSecondaryIconButton(onClick = onCloseSettings, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_close),
                            contentDescription = stringResource(R.string.spacepro_close),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            }
            MainContentSlot.WebParity -> {
                {
                    SpatialSecondaryIconButton(onClick = onCloseWebDestination, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_back),
                            contentDescription = stringResource(R.string.spacepro_web_back),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            }
            else -> if (state.sidebarCollapsed && state.workspaceMode != WorkspaceMode.Unpaired) {
                {
                    SpatialSecondaryIconButton(onClick = onToggleSidebar, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_arrow_right),
                            contentDescription = stringResource(R.string.spacepro_sidebar_show),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            } else null
        },
        trailingActions = {
            val palette = LocalSpatialPalette.current
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                OverviewWindowButton(open = state.overviewWindowOpen, onClick = onOverview)
                if (state.workspaceMode == WorkspaceMode.Demo) {
                    Button(
                        onClick = onExitDemo,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(text = stringResource(R.string.spacepro_exit_demo), style = spatialMetaStyle(), maxLines = 1)
                    }
                }
            }
        },
    )
}

/**
 * Opens the Overview glance window, or, while it is open, brings it back in front of the user (#21529): PICO OS 6 has
 * no head-locked window, so a recall reopens it where the user is looking.
 */
@Composable
private fun OverviewWindowButton(open: Boolean, onClick: () -> Unit) {
    val palette = LocalSpatialPalette.current
    Button(
        onClick = onClick,
        size = ButtonDefaults.Regular,
        modifier = Modifier.spatialCompactHitTarget(),
        colors = ButtonDefaults.buttonColors(
            containerColor = palette.controlFill,
            contentColor = palette.primaryInk,
        ),
        leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_usage, tint = palette.primaryInk) },
    ) {
        Text(
            text = stringResource(if (open) R.string.spacepro_overview_recall else R.string.spacepro_overview_open),
            style = spatialMetaStyle(),
            maxLines = 1,
        )
    }
}

@Composable
internal fun NoticeStrip(notice: String, onDismiss: () -> Unit) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 24.dp, vertical = 6.dp)
            .adaptiveGlassSurface(fill = palette.floatingGlass, rim = palette.rimLight)
            .padding(horizontal = 16.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = notice,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
            modifier = Modifier.weight(1f),
            maxLines = 2,
        )
        SpatialSecondaryIconButton(onClick = onDismiss, modifier = Modifier.spatialIconTarget()) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_close),
                contentDescription = stringResource(R.string.spacepro_close),
                modifier = Modifier.size(22.dp),
            )
        }
    }
}

/**
 * Canonical Persona visionOS / PICO OS 6 bottom "Needs You" floating glass ornament:
 * hidden completely when `waitingCount == 0`, styled in Persona's canonical Needs You Blue when active.
 */
@Composable
private fun VisionNeedsYouOrnament(
    waitingCount: Int,
    followPoints: Set<ViewPoint>,
    onGo: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var mounted by remember { mutableStateOf(waitingCount > 0) }
    var visible by remember { mutableStateOf(waitingCount > 0) }
    var displayedCount by remember { mutableStateOf(waitingCount.coerceAtLeast(1)) }

    LaunchedEffect(waitingCount) {
        if (waitingCount > 0) {
            displayedCount = waitingCount
            mounted = true
            visible = true
        } else if (mounted) {
            visible = false
            delay(200L)
            mounted = false
        }
    }

    if (!mounted) return

    Toolbar(followViewpoints = followPoints) {
        AnimatedVisibility(
            visible = visible,
            enter = SpatialMotion.OrnamentEnter,
            exit = SpatialMotion.OrnamentExit,
        ) {
            Row(
                modifier = Modifier
                    .adaptiveGlassSurface(
                        fill = palette.floatingGlass,
                        rim = palette.rimLight,
                        radius = SpatialTokens.PillRadius,
                        elevation = 4.dp,
                    )
                    .padding(start = 18.dp, end = 8.dp, top = 6.dp, bottom = 6.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(14.dp),
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_bell),
                    contentDescription = null,
                    modifier = Modifier.size(20.dp),
                    tint = palette.needsYouDot,
                )
                Text(
                    text = stringResource(R.string.spacepro_needs_you_summary),
                    style = spatialSubtitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                )
                CountPill(count = displayedCount, accent = palette.needsYouText)
                Spacer(modifier = Modifier.width(2.dp))
                Button(
                    onClick = onGo,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.needsYouDot,
                        contentColor = Color.White,
                    ),
                    trailingIcon = {
                        SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right, tint = Color.White)
                    },
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_needs_you_go),
                        style = spatialBodyStyle(),
                        maxLines = 1,
                    )
                }
            }
        }
    }
}
